package bundlev2

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"
	"time"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/authority"
	"github.com/weaveplatform/artifactweave/internal/releases/core/events"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// DefaultUpdateWait is how long an update or a finalize waits for a draft
// that another request holds.
const DefaultUpdateWait = 30 * time.Second

// ErrNotDraft is an update or a finalize of a version that is no draft, a
// finalized one included. The two operations answer it each in its own
// captured words.
var ErrNotDraft = fmt.Errorf("the release bundle version is not a draft: %w", kernel.ErrForbidden)

// errLockWait ends the wait for a draft's lock: the cause the wait's
// context is cancelled with, which tells it from the request's own end.
var errLockWait = errors.New("the wait for the release bundle version ended")

// errNoDraft is a draft recorded without the document that is stored with
// it.
var errNoDraft = errors.New("the draft's document is not stored")

func beingUpdated(k model.VersionKey) error {
	return apierror.New(http.StatusConflict, "Release Bundle "+k.String()+" is being updated")
}

// draftDocument is release-bundle.json.draft, the unsigned document a draft
// holds where a version holds its signed statement, with the members and in
// the order captured. Statement is what a finalize would sign, with draft
// true; it is also the draft's only record of its sources and filters.
type draftDocument struct {
	Statement     Statement       `json:"statement"`
	Artifacts     []draftArtifact `json:"artifacts"`
	Created       string          `json:"created"`
	CreatedMillis int64           `json:"createdMillis"` //nolint:tagliatelle // the captured name
	Draft         bool            `json:"draft"`
	Origin        string          `json:"origin"`
	CreatedBy     string          `json:"createdBy"` //nolint:tagliatelle // the captured name
	ServiceID     string          `json:"serviceId"` //nolint:tagliatelle // the captured name
}

// draftArtifact is one file of a draft's document. Path is the file's
// folder and Name its last segment.
type draftArtifact struct {
	Path           string            `json:"path"`
	Name           string            `json:"name"`
	PackageType    string            `json:"packageType"`         //nolint:tagliatelle // the captured name
	Role           string            `json:"packageArtifactRole"` //nolint:tagliatelle // the captured name
	SourceRepoKey  string            `json:"sourceRepoKey"`       //nolint:tagliatelle // the captured name
	SHA256         string            `json:"sha256"`
	Size           int64             `json:"size"`
	Properties     []SubjectProperty `json:"properties"`
	SourceIDs      []int             `json:"sourceIds"`      //nolint:tagliatelle // the captured name
	SourceRepoPath string            `json:"sourceRepoPath"` //nolint:tagliatelle // the captured name
	PathAndName    string            `json:"pathAndName"`    //nolint:tagliatelle // the captured name
}

// draftContent is the document of the draft v with its files in subject
// order, its sources and its filters. Equal input gives equal bytes.
func draftContent(v model.Version, files []model.VersionFile, sources []Source, filters Filters) ([]byte, error) {
	artifacts := make([]draftArtifact, 0, len(files))
	for _, f := range files {
		// A file at the repository's root has the folder "", as captured,
		// and not the "." the item queries name it by.
		folder, name := path.Split(f.Path)
		folder = strings.TrimSuffix(folder, "/")
		role := f.Role
		if role == "" {
			role = RoleStandalone
		}
		artifacts = append(artifacts, draftArtifact{
			Path: folder, Name: name, PackageType: f.PackageType, Role: role, SourceRepoKey: f.SourceRepository,
			SHA256: f.SHA256, Size: f.Size, Properties: subjectProperties(f.Properties),
			SourceIDs: append([]int{}, f.SourceIDs...), SourceRepoPath: f.SourceRepository + "/" + f.Path,
			PathAndName: f.Path,
		})
	}
	return encode(draftDocument{
		Statement: NewStatement(v, files, sources, filters), Artifacts: artifacts,
		Created: v.Created.UTC().Format(timestampLayout), CreatedMillis: v.Created.UnixMilli(),
		Draft: true, Origin: originRLM, CreatedBy: v.CreatedBy, ServiceID: v.ServiceID,
	})
}

// readDraft reads the statement of the draft k out of its document. The
// document is stored in the transaction that records the draft, so one
// that is missing or unreadable is a fault.
func readDraft(ctx context.Context, items artifactsapi.BundleItems, k model.VersionKey) (Statement, error) {
	r, err := items.Open(ctx, k.Repository, k.DraftPath())
	if errors.Is(err, kernel.ErrNotFound) {
		return Statement{}, fmt.Errorf("release bundle %s: %w", k, errNoDraft)
	}
	if err != nil {
		return Statement{}, fmt.Errorf("open the draft document of release bundle %s: %w", k, err)
	}
	raw, err := io.ReadAll(r)
	if cerr := r.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return Statement{}, fmt.Errorf("read the draft document of release bundle %s: %w", k, err)
	}
	var doc draftDocument
	if err := json.Unmarshal(raw, &doc); err != nil {
		return Statement{}, fmt.Errorf("the draft document of release bundle %s: %w", k, err)
	}
	if doc.Statement.Type != StatementType || doc.Statement.PredicateType != PredicateType {
		return Statement{}, fmt.Errorf("the draft document of release bundle %s holds no statement: %w", k, kernel.ErrInvalid)
	}
	return doc.Statement, nil
}

func (s Service) updateWait() time.Duration {
	if s.UpdateWait > 0 {
		return s.UpdateWait
	}
	return DefaultUpdateWait
}

// lockWaited reports whether err ended a wait for a draft another request
// holds: the wait's own cancellation, or SQLite's refusal of a writer that
// waited out its busy timeout, which no typed error of the stores carries.
func lockWaited(ctx context.Context, err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(context.Cause(ctx), errLockWait) {
		return true
	}
	text := err.Error()
	return strings.Contains(text, "SQLITE_BUSY") || strings.Contains(text, "database is locked")
}

// draftOf reads the version k for an update or a finalize before anything
// else is done for it: RecordNotFound when it is not recorded, ErrNotDraft
// when it is no draft. It takes the draft's lock, and gives it up again,
// for the limit on the wait. A plain read would pass a draft that another
// request holds wherever readers do not wait for writers, and what the
// request does next, the reads of its sources or of its key pair, opens
// transactions of its own: those wait for the instance's storage
// accounting, which the holder's transaction has, with nothing to end the
// wait.
func (s Service) draftOf(ctx context.Context, k model.VersionKey) (model.Version, error) {
	var out model.Version
	err := s.locked(ctx, k, func(_ context.Context, v model.Version) error {
		out = v
		return nil
	})
	return out, err
}

// locked runs fn in a transaction that holds the lock of the draft k, with
// the draft as it is under the lock. The caller's authority to create is
// asked again first, as it is now. A version that is gone is
// RecordNotFound and one that is no draft any more ErrNotDraft: the checks
// a request made before were on unlocked state.
//
// Taking the lock waits no longer than the wait, and then answers 409. The
// limit is on the acquisition alone, wherever it waits (for the store's one
// connection or gate, in BEGIN, or for the row), and on nothing after it:
// the timer is stopped once the version is read under the lock, so a
// request that holds the lock is never cut off.
func (s Service) locked(ctx context.Context, k model.VersionKey, fn func(context.Context, model.Version) error) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	timer := time.AfterFunc(s.updateWait(), func() { cancel(errLockWait) })
	defer timer.Stop()
	err := s.Store.Tx(ctx, func(ctx context.Context) error {
		if err := s.Authority.AllowCurrent(ctx, k, authority.Create); err != nil {
			return err //nolint:wrapcheck // a typed refusal, or the authority's own fault
		}
		v, err := s.Store.Versions().GetForUpdate(ctx, k)
		// Stop reports false for a timer that fired, and for one stopped
		// before, which is no end of the wait: the context tells them apart.
		timer.Stop()
		if cause := context.Cause(ctx); cause != nil {
			// The wait, or the request, ended as the lock came: the
			// context is cancelled, and nothing more can be written with it.
			return cause //nolint:wrapcheck // told apart by lockWaited
		}
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			return RecordNotFound(k)
		case err != nil:
			return fmt.Errorf("read release bundle %s: %w", k, err)
		case !v.Draft():
			return ErrNotDraft
		}
		return fn(ctx, v)
	})
	if lockWaited(ctx, err) {
		return beingUpdated(k)
	}
	return err //nolint:wrapcheck // the callback names its failures
}

// UpdateRequest is an update of a draft whose form has been checked.
type UpdateRequest struct {
	Key model.VersionKey
	// Project is the request's project, as CreateRequest's.
	Project string
	Items   []SourceItem
	// Filters narrow the files this request adds, never the ones the draft
	// holds.
	Filters Filters
	// FailFast and Manual are SourceRequest's.
	FailFast, Manual bool
	// DryRun answers what the update would add and writes nothing.
	DryRun bool
	// Wait answers once the added files are copied.
	Wait bool
}

// Update adds the files of in's sources to the draft in.Key and returns
// the draft and how many files it gained: those it did not hold, and those
// that took a held file's place.
//
// The sources are resolved as the caller before the draft is locked, so a
// query or a build read holds no lock. Under the lock the new files meet
// the held ones (mergeDraft). An update that adds nothing, and a dry run,
// write nothing: neither the request's sources nor its filters are
// recorded. Otherwise one transaction replaces the files, rewrites the
// draft's document with the sources and the filters appended, and queues
// the copy. A request that fails leaves the draft as it was, and no FAILED
// record.
func (s Service) Update(ctx context.Context, in UpdateRequest) (model.Version, int, error) {
	if _, err := s.draftOf(ctx, in.Key); err != nil {
		return model.Version{}, 0, err
	}
	files, sources, err := s.Resolve(ctx, SourceRequest{
		Key: in.Key, Items: in.Items, FailFast: in.FailFast, Manual: in.Manual, FirstID: 1,
		Project: in.Project, Filters: in.Filters,
	})
	if err != nil {
		return model.Version{}, 0, err
	}
	var (
		out   model.Version
		added int
	)
	err = s.locked(ctx, in.Key, func(ctx context.Context, v model.Version) error {
		held, err := s.files(ctx, v.Key)
		if err != nil {
			return fmt.Errorf("files of release bundle %s: %w", v.Key, err)
		}
		st, err := readDraft(ctx, s.Items, v.Key)
		if err != nil {
			return err
		}
		// The sources were numbered from 1 before the lock: under it the
		// draft's own count is known, and two updates cannot share a number.
		// Copies are renumbered, so a transaction the store runs again
		// starts from the same numbers.
		base := 0
		for _, source := range st.Predicate.Sources {
			base = max(base, source.ID)
		}
		sources := append([]Source{}, sources...)
		for i := range sources {
			sources[i].ID += base
		}
		files := append([]model.VersionFile{}, files...)
		for i := range files {
			ids := make([]int, 0, len(files[i].SourceIDs))
			for _, id := range files[i].SourceIDs {
				ids = append(ids, id+base)
			}
			files[i].SourceIDs = ids
		}
		merged, n, err := mergeDraft(v.Key, held, files, in.Manual, in.FailFast)
		if err != nil {
			return err
		}
		out, added = v, n
		if in.DryRun || n == 0 {
			return nil
		}
		v.ArtifactCount, v.Updated = len(merged), s.now()
		filters := Filters{
			Included: append(st.Predicate.Filters.Included, in.Filters.Included...),
			Excluded: append(st.Predicate.Filters.Excluded, in.Filters.Excluded...),
		}
		content, err := draftContent(v, merged, append(st.Predicate.Sources, sources...), filters)
		if err != nil {
			return err
		}
		if err := s.Store.Versions().Update(ctx, v); err != nil {
			return fmt.Errorf("update release bundle %s: %w", v.Key, err)
		}
		if err := s.Store.VersionFiles().Replace(ctx, v.Key, merged); err != nil {
			return fmt.Errorf("files of release bundle %s: %w", v.Key, err)
		}
		if err := s.Items.Put(ctx, artifactsapi.BundlePut{
			Repository: v.Key.Repository, Path: v.Key.DraftPath(), Content: content,
		}); err != nil {
			return fmt.Errorf("draft document of release bundle %s: %w", v.Key, err)
		}
		out = v
		return s.enqueue(ctx, v.Key)
	})
	if err != nil {
		return model.Version{}, 0, err
	}
	if in.Wait && !in.DryRun {
		if err := s.Snapshot.Run(ctx, in.Key); err != nil {
			return model.Version{}, 0, fmt.Errorf("snapshot of release bundle %s: %w", in.Key, err)
		}
	}
	return out, added, nil
}

// enqueue queues the copy of k's files, in the transaction in ctx.
func (s Service) enqueue(ctx context.Context, k model.VersionKey) error {
	// Marshal cannot fail: the payload holds strings alone.
	payload, _ := json.Marshal(snapshotRequest{Repository: k.Repository, Name: k.Name, Version: k.Version})
	return s.Work.Enqueue(ctx, SnapshotKind, k.String(), payload) //nolint:wrapcheck // the queue names the item
}

// mergeDraft adds the files an update resolved to the ones its draft
// holds, and returns the draft's files in subject order and how many the
// update added. A new file at a package type and path the draft does not
// hold is appended. At one it holds, as captured:
//
//   - other content is a failure in both modes, and the held file stays;
//   - the same content from the same repository is the same file: it
//     changes nothing, and counts as nothing added;
//   - the same content from another repository is a failure with manual,
//     which names the held file by where the draft stores it. Otherwise
//     the file created later is kept, the new one when both were created
//     at the same instant, as among a create's own sources: a new file
//     that is kept takes the held one's place and counts as added. The
//     time is the one recorded when the held file was added, whatever has
//     become of its source since.
//
// With failFast the first failure ends the merge; without it each is told.
func mergeDraft(
	k model.VersionKey, held, added []model.VersionFile, manual, failFast bool,
) ([]model.VersionFile, int, error) {
	type place struct{ packageType, path string }
	out := append([]model.VersionFile{}, held...)
	at := make(map[place]int, len(out))
	for i, f := range out {
		at[place{f.PackageType, f.Path}] = i
	}
	var (
		failed failures
		count  int
	)
	for _, f := range added {
		p := place{f.PackageType, f.Path}
		i, taken := at[p]
		if !taken {
			at[p] = len(out)
			out = append(out, f)
			count++
			continue
		}
		h := out[i]
		switch {
		case h.SHA256 != f.SHA256:
			failed.add(http.StatusBadRequest,
				"Conflicting source artifact: "+f.Path+"; multiple binaries for the same package type and path")
		case h.SourceRepository == f.SourceRepository:
		case manual:
			failed.add(http.StatusBadRequest,
				"Conflicting source artifacts: multiple source repositories for the same package type and path: "+
					k.Repository+"/"+h.StoredPath(k)+" vs "+f.SourceRepository+"/"+f.Path)
		case h.SourceCreated.After(f.SourceCreated):
		default:
			out[i] = f
			count++
		}
		if failed.done(failFast) {
			break
		}
	}
	if err := failed.err(); err != nil {
		return nil, 0, err
	}
	for i := range out {
		out[i].Position = i
	}
	return out, count, nil
}

// signerName is the pair a finalize signs with, as Signer takes it: the
// one the request names, or else the draft's own. The default pair is ""
// when it is the draft's own and not named by the request, so that one
// deleted since the draft was made is created again, as a create without
// a header would.
func signerName(keyName, draftKey string) string {
	switch {
	case keyName != "":
		return keyName
	case draftKey == model.DefaultKeyName:
		return ""
	}
	return draftKey
}

// FinalizeRequest is a finalize whose form has been checked.
type FinalizeRequest struct {
	Key model.VersionKey
	// KeyName is the signing key pair the request names, "" for the
	// draft's own.
	KeyName string
	// Wait answers once the version is COMPLETED.
	Wait bool
}

// FinalizeDraft makes the draft in.Key final and returns its record:
// STARTED, or COMPLETED when in.Wait let the copy finish. The key pair is
// prepared before the draft is locked, since the default one may have to
// be created; a pair that is not known is 404 and leaves the draft as it
// was. Of two requests at once, the second finds the version final under
// the lock and answers ErrNotDraft without signing again.
func (s Service) FinalizeDraft(ctx context.Context, in FinalizeRequest) (model.Version, error) {
	v, err := s.draftOf(ctx, in.Key)
	if err != nil {
		return model.Version{}, err
	}
	if _, err := s.Signer.Prepare(ctx, signerName(in.KeyName, v.KeyName)); err != nil {
		return model.Version{}, err
	}
	var out model.Version
	err = s.locked(ctx, in.Key, func(ctx context.Context, v model.Version) error {
		out, err = s.finalize(ctx, v, in.KeyName)
		return err
	})
	if err != nil {
		return model.Version{}, err
	}
	if !in.Wait {
		return out, nil
	}
	if err := s.Snapshot.Run(ctx, in.Key); err != nil {
		return model.Version{}, fmt.Errorf("snapshot of release bundle %s: %w", in.Key, err)
	}
	return s.Version(ctx, in.Key)
}

// Finalize makes the draft k final, signed by keyName ("" for the draft's
// own key), inside the transaction in ctx: the version it returns is
// STARTED and its snapshot item is queued. RecordNotFound when k is not
// recorded, ErrNotDraft when k is not a draft. It signs with Seal, which
// creates no pair: the caller has called Signer.Prepare before opening the
// transaction.
func (s Service) Finalize(ctx context.Context, k model.VersionKey, keyName string) (model.Version, error) {
	var out model.Version
	err := s.Store.Tx(ctx, func(ctx context.Context) error {
		v, err := s.Store.Versions().GetForUpdate(ctx, k)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			return RecordNotFound(k)
		case err != nil:
			return fmt.Errorf("read release bundle %s: %w", k, err)
		case !v.Draft():
			return ErrNotDraft
		}
		out, err = s.finalize(ctx, v, keyName)
		return err
	})
	return out, err //nolint:wrapcheck // the callback names its failures
}

// finalize signs the locked draft v and stores it as a version that waits
// for its copy. The statement is the draft's, with draft false and the
// draft's own creation time: its files as recorded, and the sources and
// filters its document collected. The signed statement takes the document's
// place. Whether the draft's files are all copied the record does not say,
// so the version always passes through STARTED, and the snapshot, which is
// safe to repeat, is what completes it.
func (s Service) finalize(ctx context.Context, v model.Version, keyName string) (model.Version, error) {
	files, err := s.files(ctx, v.Key)
	if err != nil {
		return model.Version{}, fmt.Errorf("files of release bundle %s: %w", v.Key, err)
	}
	st, err := readDraft(ctx, s.Items, v.Key)
	if err != nil {
		return model.Version{}, err
	}
	v.Status, v.Updated = model.VersionStarted, s.now()
	envelope, keyID, err := s.Signer.Seal(ctx, signerName(keyName, v.KeyName),
		NewStatement(v, files, st.Predicate.Sources, st.Predicate.Filters))
	if err != nil {
		return model.Version{}, err
	}
	sum := sha256.Sum256(envelope)
	v.KeyName, v.ManifestSHA256 = keyID, hex.EncodeToString(sum[:])
	if err := s.Items.Put(ctx, artifactsapi.BundlePut{
		Repository: v.Key.Repository, Path: v.Key.ManifestPath(), Content: envelope,
	}); err != nil {
		return model.Version{}, fmt.Errorf("statement of release bundle %s: %w", v.Key, err)
	}
	if err := s.Items.Delete(ctx, v.Key.Repository, v.Key.DraftPath()); err != nil {
		return model.Version{}, fmt.Errorf("draft document of release bundle %s: %w", v.Key, err)
	}
	if err := s.Store.Versions().Update(ctx, v); err != nil {
		return model.Version{}, fmt.Errorf("update release bundle %s: %w", v.Key, err)
	}
	if err := events.EmitVersion(ctx, s.Store, releasesapi.ReleaseBundleV2Started, v, events.VersionChange{
		At: v.Updated, Created: begun(v),
	}); err != nil {
		return model.Version{}, err //nolint:wrapcheck // names the event
	}
	return v, s.enqueue(ctx, v.Key)
}
