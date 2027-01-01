package bundlev2

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/releases/core/authority"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// DeleteKind is the work item that finishes a delete the request did not
// wait for, keyed "<repository>/<name>/<version>".
const DeleteKind = "releases.delete-bundle-v2"

// PromotionRemover removes every promotion of k with the files it placed,
// inside the transaction in ctx. Deleter calls it before the
// version's rows go.
type PromotionRemover interface {
	RemoveAll(ctx context.Context, k model.VersionKey) error
}

// refusal is an answer to a client that also matches one of the kernel's
// sentinels, so that a caller inside the module can tell it with errors.Is
// and a handler answers it as it is.
type refusal struct {
	answer error
	kind   error
}

func (r *refusal) Error() string { return r.answer.Error() }

func (r *refusal) Unwrap() []error { return []error{r.answer, r.kind} }

func notRecorded(k model.VersionKey) error {
	return &refusal{answer: RecordNotFound(k), kind: kernel.ErrNotFound}
}

// notDeletable refuses the delete of a version that is being copied or is
// already being deleted, with the answer captured for DELETING: 400, and a
// text that names the status and not the version. Neither status lasts:
// the copy ends the one as COMPLETED or FAILED, and the queue ends the
// other by removing the version or, when it cannot, by putting back the
// status it had (Deleter.Run). Inside the module it is still a conflict.
func notDeletable(status model.VersionStatus) error {
	return &refusal{
		answer: apierror.New(http.StatusBadRequest, "Invalid status: "+string(status)+" for Release Bundle deletion"),
		kind:   kernel.ErrConflict,
	}
}

// NoDeletedVersion is the captured answer of a restore that finds no
// deleted version of k.
func NoDeletedVersion(k model.VersionKey) error {
	return apierror.New(http.StatusNotFound, "No deleted Release Bundle to restore: "+k.String())
}

// deleteRequest is a DeleteKind item's payload: the version, who asked, and
// the status the version had, which DELETING has overwritten in its record
// and which decides whether it is kept for a restore.
type deleteRequest struct {
	Repository string `json:"repository"`
	Name       string `json:"name"`
	Version    string `json:"version"`
	By         string `json:"by"`
	Status     string `json:"status"`
}

// Deleter removes release bundle v2 versions, at once or from the work
// queue. A version that was COMPLETED is kept for a restore: its content is
// held, so that garbage collection keeps it with no file referring to it,
// and its record is stored as a deleted version. It checks no permission.
type Deleter struct {
	Store port.Store
	Items artifactsapi.BundleItems
	// Work takes the item of a delete that is not waited for.
	Work Enqueuer
	// Promotions removes what the version's promotions placed; nil while no
	// promotion can exist.
	Promotions PromotionRemover
	// Evidence removes the evidence about the version; nil without the
	// evidence module.
	Evidence evidenceapi.Recorder
	// Now is the clock a deletion's time is read from; nil means time.Now.
	Now func() time.Time
	// Log takes the word of a delete the queue gave up on; nil discards it.
	Log *slog.Logger
}

func (d Deleter) log() *slog.Logger {
	if d.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return d.Log
}

func (d Deleter) now() time.Time {
	if d.Now != nil {
		return model.Millis(d.Now())
	}
	return model.Millis(time.Now())
}

// Delete removes the version k now, recording by as who deleted it.
// kernel.ErrNotFound for no version; kernel.ErrConflict for one that is
// STARTED or DELETING. It checks no permission: the caller has.
func (d Deleter) Delete(ctx context.Context, k model.VersionKey, by string) error {
	return d.Store.Tx(ctx, func(ctx context.Context) error { return d.deleteIn(ctx, k, by) }) //nolint:wrapcheck // the callback names its failures
}

// locked reads the version k for a delete, under its lock, in the
// transaction in ctx, and refuses one that cannot be deleted now.
func (d Deleter) locked(ctx context.Context, k model.VersionKey) (model.Version, error) {
	v, err := d.Store.Versions().GetForUpdate(ctx, k)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return model.Version{}, notRecorded(k)
	case err != nil:
		return model.Version{}, fmt.Errorf("read release bundle %s: %w", k, err)
	case v.Status == model.VersionStarted || v.Status == model.VersionDeleting:
		return model.Version{}, notDeletable(v.Status)
	}
	return v, nil
}

// deleteIn is Delete inside the transaction in ctx.
func (d Deleter) deleteIn(ctx context.Context, k model.VersionKey, by string) error {
	v, err := d.locked(ctx, k)
	if err != nil {
		return err
	}
	return d.remove(ctx, v, by)
}

// markIn starts a delete that is not waited for, inside the transaction in
// ctx: the version reads DELETING from then on, and the queue's item
// removes it.
func (d Deleter) markIn(ctx context.Context, k model.VersionKey, by string) error {
	v, err := d.locked(ctx, k)
	if err != nil {
		return err
	}
	// Marshal cannot fail: the payload holds strings alone.
	payload, _ := json.Marshal(deleteRequest{
		Repository: k.Repository, Name: k.Name, Version: k.Version, By: by, Status: string(v.Status),
	})
	v.Status, v.Updated = model.VersionDeleting, d.now()
	if err := d.Store.Versions().Update(ctx, v); err != nil {
		return fmt.Errorf("mark release bundle %s as being deleted: %w", k, err)
	}
	return d.Work.Enqueue(ctx, DeleteKind, k.String(), payload) //nolint:wrapcheck // the queue names the item
}

// Run is the DeleteKind handler: it removes a version it finds DELETING,
// as the status and the user of the item's payload say. The removal is one
// transaction, so a run that was interrupted left everything in place and
// the next one does it all. A version that is gone, or that is no longer
// DELETING, needs nothing.
//
// The queue parks an item after its last attempt, and at once for a
// permanent failure, and never runs it again. A version left DELETING then
// would stay so for ever, since a new delete of it is refused. So when the
// removal fails for the last time the version gets back the status the
// payload carries, in a transaction of its own, and the delete can be
// asked for again: the new request enqueues the key, which makes the
// parked item pending with the new payload. The run's error is returned
// either way, so the item is parked with the cause.
func (d Deleter) Run(ctx context.Context, item work.WorkItem) error {
	var req deleteRequest
	if err := json.Unmarshal(item.Payload, &req); err != nil || req.Repository == "" || req.Name == "" || req.Version == "" {
		return fmt.Errorf("%w: delete request %q is not a release bundle version", work.ErrPermanent, item.Key)
	}
	k := model.VersionKey{Repository: req.Repository, Name: req.Name, Version: req.Version}
	runErr := d.removeMarked(ctx, k, req)
	if runErr == nil || !item.FinalAttempt && !errors.Is(runErr, work.ErrPermanent) {
		return runErr
	}
	restored := false
	err := d.Store.Tx(ctx, func(ctx context.Context) error {
		var err error
		restored, err = d.unmark(ctx, k, model.VersionStatus(req.Status))
		return err
	})
	if err != nil {
		// The version stays DELETING: the item is parked with both errors.
		return errors.Join(runErr, err)
	}
	if restored {
		d.log().ErrorContext(ctx, "release bundle delete given up; the version has its status back",
			"release_bundle", k.String(), "status", req.Status, "error", runErr)
	}
	return runErr
}

// unmark gives the version k, when it is still DELETING, the status it had
// before, in the transaction in ctx, and reports whether it did. A version
// that is gone or no longer DELETING is left alone. A status that no
// deletable version has is an error: the record would be of no status a
// reader knows.
func (d Deleter) unmark(ctx context.Context, k model.VersionKey, status model.VersionStatus) (bool, error) {
	v, err := d.Store.Versions().GetForUpdate(ctx, k)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("read release bundle %s: %w", k, err)
	case v.Status != model.VersionDeleting:
		return false, nil
	}
	switch status {
	case model.VersionCompleted, model.VersionFailed, model.VersionDraft:
	default:
		return false, fmt.Errorf("release bundle %s cannot go back to the status %q: %w", k, status, kernel.ErrInvalid)
	}
	v.Status, v.Updated = status, d.now()
	if err := d.Store.Versions().Update(ctx, v); err != nil {
		return false, fmt.Errorf("put release bundle %s back to %s: %w", k, status, err)
	}
	return true, nil
}

// removeMarked removes the version k when it is DELETING, in one
// transaction.
func (d Deleter) removeMarked(ctx context.Context, k model.VersionKey, req deleteRequest) error {
	return d.Store.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // the callback names its failures
		v, err := d.Store.Versions().GetForUpdate(ctx, k)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			return nil
		case err != nil:
			return fmt.Errorf("read release bundle %s: %w", k, err)
		case v.Status != model.VersionDeleting:
			return nil
		}
		v.Status = model.VersionStatus(req.Status)
		return d.remove(ctx, v, req.By)
	})
}

// remove deletes the locked version v, whose Status is the one it had
// before any DELETING, in the transaction in ctx. A version that was
// COMPLETED is kept first (keep). A FAILED version and a draft are removed
// outright and cannot be restored: neither was ever a version a client
// could use. Then what its promotions placed goes, all evidence about it,
// attached and generated, which a restore does not bring back, its folder,
// which a FAILED version may no longer have, and its rows.
func (d Deleter) remove(ctx context.Context, v model.Version, by string) error {
	if v.Status == model.VersionCompleted {
		if err := d.keep(ctx, v, by); err != nil {
			return err
		}
	}
	if d.Promotions != nil {
		if err := d.Promotions.RemoveAll(ctx, v.Key); err != nil {
			return fmt.Errorf("remove the promotions of release bundle %s: %w", v.Key, err)
		}
	}
	if d.Evidence != nil {
		if err := d.Evidence.RemoveSubject(ctx, v.Key.Repository, v.Key.ManifestPath()); err != nil {
			return fmt.Errorf("remove the evidence of release bundle %s: %w", v.Key, err)
		}
	}
	if err := d.Items.DeleteFolder(ctx, v.Key.Repository, v.Key.Folder()); err != nil {
		return fmt.Errorf("remove the folder of release bundle %s: %w", v.Key, err)
	}
	if err := d.Store.Versions().Delete(ctx, v.Key); err != nil {
		return fmt.Errorf("delete release bundle %s: %w", v.Key, err)
	}
	return nil
}

// keep stores the version v as a deleted version and holds its content:
// each file's, the signed statement's, and each build-info document's the
// statement names. A hold needs the content's true size; a file's is
// recorded, and the statement's and the documents' are counted here, since
// no record has them and they are small.
//
// An older deleted version of the same name and version is replaced: a
// version created beside a deleted one and deleted in turn. Its holds are
// released only after every new one is taken, because the two may share
// content, and releasing first could drop the last reference to it inside
// this transaction. So only the newest deleted version of a key can be
// restored, and the older one's content is not leaked.
//
// A COMPLETED version whose statement file is no longer in its folder is
// not kept: without the statement nothing could be restored, and refusing
// would leave a version that can never be deleted. The statement is read
// before any hold is taken for that reason.
func (d Deleter) keep(ctx context.Context, v model.Version, by string) error {
	k := v.Key
	st, envelopeSize, err := storedStatement(ctx, d.Items, k)
	if errors.Is(err, errNoStatement) {
		return nil
	}
	if err != nil {
		return err
	}
	entry := model.DeletedVersion{Version: v, DeletedBy: by, DeletedAt: d.now()}
	for {
		page, total, err := d.Store.VersionFiles().List(ctx, k, port.Window{Offset: len(entry.Files), Limit: bundleFilesPage})
		if err != nil {
			return fmt.Errorf("files of release bundle %s: %w", k, err)
		}
		entry.Files = append(entry.Files, page...)
		if len(page) == 0 || len(entry.Files) >= total {
			break
		}
	}
	hold := func(sha string, size int64) error {
		if err := d.Items.Hold(ctx, artifactsapi.BundleContent{SHA256: sha, Size: size}); err != nil {
			return fmt.Errorf("hold the content %s of release bundle %s: %w", sha, k, err)
		}
		entry.Held = append(entry.Held, sha)
		return nil
	}
	for _, f := range entry.Files {
		if err := hold(f.SHA256, f.Size); err != nil {
			return err
		}
	}
	if err := hold(v.ManifestSHA256, envelopeSize); err != nil {
		return err
	}
	for _, doc := range st.Documents() {
		size, err := d.size(ctx, k, k.Folder()+"/"+doc.Path)
		if err != nil {
			return err
		}
		if err := hold(doc.SHA256, size); err != nil {
			return err
		}
	}
	props, err := d.Items.Properties(ctx, k.Repository, k.ManifestPath())
	if err != nil {
		return fmt.Errorf("properties of the statement of release bundle %s: %w", k, err)
	}
	for key, values := range props {
		entry.ManifestProperties = append(entry.ManifestProperties, model.Property{Key: key, Values: append([]string{}, values...)})
	}
	slices.SortFunc(entry.ManifestProperties, func(a, b model.Property) int { return strings.Compare(a.Key, b.Key) })

	older, err := d.Store.DeletedVersions().Get(ctx, k)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
	case err != nil:
		return fmt.Errorf("read the deleted release bundle %s: %w", k, err)
	default:
		if err := release(ctx, d.Items, older); err != nil {
			return err
		}
	}
	if err := d.Store.DeletedVersions().Put(ctx, entry); err != nil {
		return fmt.Errorf("keep the deleted release bundle %s: %w", k, err)
	}
	return nil
}

// size counts the bytes of the file at path of k's repository.
func (d Deleter) size(ctx context.Context, k model.VersionKey, path string) (int64, error) {
	r, err := d.Items.Open(ctx, k.Repository, path)
	if err != nil {
		return 0, fmt.Errorf("open %s of release bundle %s: %w", path, k, err)
	}
	n, err := io.Copy(io.Discard, r)
	if cerr := r.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return 0, fmt.Errorf("read %s of release bundle %s: %w", path, k, err)
	}
	return n, nil
}

// release drops every hold of the deleted version d.
func release(ctx context.Context, items artifactsapi.BundleItems, d model.DeletedVersion) error {
	for _, sha := range d.Held {
		if err := items.Release(ctx, sha); err != nil {
			return fmt.Errorf("release the held content of release bundle %s: %w", d.Version.Key, err)
		}
	}
	return nil
}

// DeleteVersion deletes the version k for the request's caller, whose
// permission to delete it is asked again, as it is now, inside the
// transaction. With wait the version is gone when it returns; without, it
// is DELETING and the queue removes it. RecordNotFound for no version, a
// deleted one included, and the captured 400 for one that is STARTED or
// DELETING.
func (s Service) DeleteVersion(ctx context.Context, k model.VersionKey, wait bool) error {
	p, _ := kernel.FromContext(ctx)
	return s.Store.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // the callback names its failures
		if err := s.Authority.AllowCurrent(ctx, k, authority.Delete); err != nil {
			return err //nolint:wrapcheck // a typed refusal, or the authority's own fault
		}
		if wait {
			return s.Deleter.deleteIn(ctx, k, p.Name)
		}
		return s.Deleter.markIn(ctx, k, p.Name)
	})
}

// deletedPage is how many deleted versions one read of the list takes.
const deletedPage = 500

// Deleted returns one window of the deleted versions of repository that the
// caller may read, in the order DeletedVersionStore.List gives, and how
// many of those there are. The store narrows by no permission, and a
// repository keeps a deleted version only for the retention, so the whole
// list is read and narrowed here.
func (s Service) Deleted(
	ctx context.Context, repository, orderBy string, asc bool, w port.Window,
) ([]model.DeletedVersion, int, error) {
	if err := w.Check(); err != nil {
		return nil, 0, err //nolint:wrapcheck // already a store sentinel
	}
	readable := s.readable(ctx)
	var all []model.DeletedVersion
	for offset := 0; ; offset += deletedPage {
		page, total, err := s.Store.DeletedVersions().List(ctx, repository, orderBy, asc, port.Window{Offset: offset, Limit: deletedPage})
		if err != nil {
			return nil, 0, fmt.Errorf("list the deleted release bundles of %s: %w", repository, err)
		}
		for _, d := range page {
			if readable(d.Version.Key) {
				all = append(all, d)
			}
		}
		if len(page) == 0 || offset+len(page) >= total {
			break
		}
	}
	total := len(all)
	if w.Offset >= total {
		return nil, total, nil
	}
	return all[w.Offset:min(total, w.Offset+w.Limit)], total, nil
}

// Restore brings the deleted version k back as it was and returns its
// record, COMPLETED. The caller's permission to create is asked again
// inside the transaction. A live version of the key is 409 whether or not
// a deleted one exists, and no deleted version is NoDeletedVersion.
//
// The version comes back with the signed statement it had, the same bytes
// under the same SHA-256, with that file's properties, its files and its
// build-info documents, each put by the SHA-256 its hold kept. It is
// unassigned, whatever stage it had reached, since its promotions went with
// it, and it has no tag, as captured. It is STARTED until the copy has put
// every file back, which also releases the holds and removes the deleted
// entry (Snapshotter.restored).
func (s Service) Restore(ctx context.Context, k model.VersionKey) (model.Version, error) {
	err := s.Store.Tx(ctx, func(ctx context.Context) error {
		if err := s.Authority.AllowCurrent(ctx, k, authority.Create); err != nil {
			return err //nolint:wrapcheck // a typed refusal, or the authority's own fault
		}
		switch _, err := s.Store.Versions().Get(ctx, k); {
		case err == nil:
			return versionExists(k)
		case !errors.Is(err, kernel.ErrNotFound):
			return fmt.Errorf("read release bundle %s: %w", k, err)
		}
		entry, err := s.Store.DeletedVersions().Get(ctx, k)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			return NoDeletedVersion(k)
		case err != nil:
			return fmt.Errorf("read the deleted release bundle %s: %w", k, err)
		}
		v, err := s.inProject(ctx, entry.Version)
		if err != nil {
			return err
		}
		v.Status, v.Messages, v.Tag, v.Updated = model.VersionStarted, nil, "", s.now()
		v.CurrentStage, v.CurrentPromotion, v.ReleaseStatus = "", time.Time{}, model.PreRelease
		switch err := s.Store.Versions().Create(ctx, v); {
		case errors.Is(err, kernel.ErrConflict):
			// A create that slipped in since the read above.
			return versionExists(k)
		case err != nil:
			return fmt.Errorf("record release bundle %s: %w", k, err)
		}
		if err := s.Store.VersionFiles().Add(ctx, k, entry.Files); err != nil {
			return fmt.Errorf("files of release bundle %s: %w", k, err)
		}
		props := make(map[string][]string, len(entry.ManifestProperties))
		for _, p := range entry.ManifestProperties {
			props[p.Key] = append([]string{}, p.Values...)
		}
		if err := s.Items.Put(ctx, artifactsapi.BundlePut{
			Repository: k.Repository, Path: k.ManifestPath(), SHA256: v.ManifestSHA256, Properties: props,
		}); err != nil {
			return fmt.Errorf("statement of release bundle %s: %w", k, err)
		}
		// The documents are put here and not left to the copy: the statement
		// just stored is the only list of them.
		st, _, err := storedStatement(ctx, s.Items, k)
		if err != nil {
			return err
		}
		for _, doc := range st.Documents() {
			if err := s.Items.Put(ctx, artifactsapi.BundlePut{
				Repository: k.Repository, Path: k.Folder() + "/" + doc.Path, SHA256: doc.SHA256,
			}); err != nil {
				return fmt.Errorf("document %s of release bundle %s: %w", doc.Path, k, err)
			}
		}
		return s.enqueue(ctx, k)
	})
	if err != nil {
		return model.Version{}, err //nolint:wrapcheck // the callback names its failures
	}
	if err := s.Snapshot.Run(ctx, k); err != nil {
		return model.Version{}, fmt.Errorf("snapshot of release bundle %s: %w", k, err)
	}
	return s.Version(ctx, k)
}
