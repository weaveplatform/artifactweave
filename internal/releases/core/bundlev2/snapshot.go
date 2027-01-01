package bundlev2

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/events"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// DefaultSnapshotBatch is how many files one snapshot transaction copies.
const DefaultSnapshotBatch = 100

// errSettled stops a snapshot whose version was deleted, completed or
// failed since it began: there is nothing left to do.
var errSettled = errors.New("the version is no longer waiting for its files")

// errNoStatement is a version recorded without the signed statement that is
// stored with it.
var errNoStatement = errors.New("the signed statement is not stored")

// contentGone is a file of a version whose content the blob store no longer
// holds: its source was removed and collected between the request and the
// copy.
type contentGone struct{ file model.VersionFile }

func (e *contentGone) Error() string {
	return "Release Bundle source artifact content is no longer stored: " +
		e.file.SourceRepository + "/" + e.file.Path
}

// Snapshotter copies the files of a version into its folder in the storing
// repository (research 47, "Snapshot and storing repository"), by SHA-256
// from the blob store, so that deleting a source afterwards changes
// nothing.
type Snapshotter struct {
	Store port.Store
	Items artifactsapi.BundleItems
	// Batch bounds a transaction; DefaultSnapshotBatch when zero or less.
	Batch int
	// Now is the clock a version's update time is read from; nil means
	// time.Now.
	Now func() time.Time
	Log *slog.Logger
}

func (s Snapshotter) log() *slog.Logger {
	if s.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return s.Log
}

func (s Snapshotter) now() time.Time {
	if s.Now != nil {
		return model.Millis(s.Now())
	}
	return model.Millis(time.Now())
}

// Run puts every file of the version k into its folder and, when it finds k
// STARTED, marks it COMPLETED. A draft's files are copied as they are
// added, so that a source removed while the draft is open is already held;
// the draft keeps its status, and the run that follows its finalize
// completes it. It is safe to repeat: no port says whether a
// file is in place, so a repeated run puts every file again, and a put of
// the same SHA-256 at the same path replaces the file by equal content, as
// v1's Storer.Run does. Each batch runs under the version's lock, so a
// delete that committed since the last one stops the copy instead of being
// outlived by it.
//
// nil when k is gone or needs nothing; an error wrapping work.ErrPermanent
// when content was collected and the version is now FAILED.
func (s Snapshotter) Run(ctx context.Context, k model.VersionKey) error {
	v, err := s.Store.Versions().Get(ctx, k)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return nil
	case err != nil:
		return fmt.Errorf("read release bundle %s: %w", k, err)
	case !copying(v.Status):
		return nil
	}
	draft := v.Draft()
	batch := s.Batch
	if batch <= 0 {
		batch = DefaultSnapshotBatch
	}
	for offset, total := 0, 1; offset < total; offset += batch {
		err := s.Store.Tx(ctx, func(ctx context.Context) error {
			if err := s.waiting(ctx, k); err != nil {
				return err
			}
			files, n, err := s.Store.VersionFiles().List(ctx, k, port.Window{Offset: offset, Limit: batch})
			if err != nil {
				return fmt.Errorf("files of release bundle %s: %w", k, err)
			}
			total = n
			for _, f := range files {
				if err := s.put(ctx, k, f); err != nil {
					return err
				}
			}
			return nil
		})
		var gone *contentGone
		switch {
		case errors.Is(err, errSettled):
			return nil
		case errors.As(err, &gone):
			return s.collected(ctx, k, gone)
		case err != nil:
			return err //nolint:wrapcheck // the callback names its failures
		}
	}
	err = s.Store.Tx(ctx, func(ctx context.Context) error {
		cur, err := s.Store.Versions().GetForUpdate(ctx, k)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			return nil
		case err != nil:
			return fmt.Errorf("read release bundle %s: %w", k, err)
		case !copying(cur.Status):
			return nil
		case draft && !cur.Draft():
			// Finalized while this run copied: an update may have added
			// files after this run listed them, so it must not complete
			// the version. The item the finalize queued copies them all.
			return nil
		}
		// Under the same lock as the completion, so a version is never
		// COMPLETED without the documents its statement names.
		if err := s.documents(ctx, k, cur.Draft()); err != nil {
			return err
		}
		if cur.Draft() {
			return nil
		}
		restored, err := s.restored(ctx, cur)
		if err != nil {
			return err
		}
		created := begun(cur)
		if restored {
			// A restore is announced by its end alone, as the version it
			// was before.
			created = cur.Created
		}
		cur.Status, cur.Updated = model.VersionCompleted, s.now()
		if err := s.Store.Versions().Update(ctx, cur); err != nil {
			return err //nolint:wrapcheck // named below
		}
		return events.EmitVersion(ctx, s.Store, releasesapi.ReleaseBundleV2Completed, cur, //nolint:wrapcheck // as above
			events.VersionChange{At: cur.Updated, Created: created})
	})
	var gone *contentGone
	switch {
	case errors.As(err, &gone):
		return s.collected(ctx, k, gone)
	case err != nil:
		return fmt.Errorf("complete release bundle %s: %w", k, err)
	}
	return nil
}

// begun is the time the events of the STARTED version v report as its
// creation, as captured: for a draft made final the time of that, which the
// record and the statement do not take over. It is v's update time, which
// nothing changes between the version's start and its end; for a version
// that was no draft that is its creation time. SetTag, which may write the
// version in between, must leave the update time alone, or the later events
// would name another creation time than the start did.
func begun(v model.Version) time.Time { return v.Updated }

// restoring returns the deleted entry that the version v is being restored
// from, and whether there is one.
//
// An entry is v's own only when it has v's signed statement and creation
// time: a version created anew beside a deleted one of its name and version
// has neither, and that entry stays, restorable until the new version is
// deleted in turn. For a version that was never deleted, and for a repeated
// run, there is no entry.
func (s Snapshotter) restoring(ctx context.Context, v model.Version) (model.DeletedVersion, bool, error) {
	entry, err := s.Store.DeletedVersions().Get(ctx, v.Key)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return model.DeletedVersion{}, false, nil
	case err != nil:
		return model.DeletedVersion{}, false, fmt.Errorf("read the deleted release bundle %s: %w", v.Key, err)
	}
	return entry, entry.Version.ManifestSHA256 == v.ManifestSHA256 && entry.Version.Created.Equal(v.Created), nil
}

// restored ends the keeping of a deleted version once the version v, which
// a restore made of it, has every file in place again: the holds that kept
// its content are released and the deleted entry is removed, in the
// transaction that completes v. Until then the holds are what the copy
// reads, so they must outlive it. It reports whether v is a restored
// version: one that is not has no entry, and nothing is done.
func (s Snapshotter) restored(ctx context.Context, v model.Version) (bool, error) {
	entry, found, err := s.restoring(ctx, v)
	if err != nil || !found {
		return false, err
	}
	if err := release(ctx, s.Items, entry); err != nil {
		return false, err
	}
	if err := s.Store.DeletedVersions().Remove(ctx, v.Key); err != nil {
		return false, fmt.Errorf("forget the deleted release bundle %s: %w", v.Key, err)
	}
	return true, nil
}

// copying reports whether a version in status takes files into its folder:
// one being created, and a draft.
func copying(status model.VersionStatus) bool {
	return status == model.VersionStarted || status == model.VersionDraft
}

// waiting locks the version and returns errSettled unless it is still
// STARTED or a draft.
func (s Snapshotter) waiting(ctx context.Context, k model.VersionKey) error {
	cur, err := s.Store.Versions().GetForUpdate(ctx, k)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return errSettled
	case err != nil:
		return fmt.Errorf("read release bundle %s: %w", k, err)
	case !copying(cur.Status):
		return errSettled
	}
	return nil
}

// documents copies the build-info document of each build the version was
// made from to builds/<build repository>/<name>/<number>-<started
// millis>.json of its folder. No record lists them: the signed statement
// does, so it is read back and each document it names is put by its
// SHA-256. A put of content already at its path changes nothing, so the
// step is safe to repeat. The statement is stored in the transaction that
// records the version, so one that is missing is a fault: the version must
// not become COMPLETED without its signature. A draft has no signed
// statement: its statement is read out of its own document.
func (s Snapshotter) documents(ctx context.Context, k model.VersionKey, draft bool) error {
	var (
		st  Statement
		err error
	)
	if draft {
		st, err = readDraft(ctx, s.Items, k)
	} else {
		st, err = s.statement(ctx, k)
	}
	if err != nil {
		return err
	}
	for _, doc := range st.Documents() {
		err := s.Items.Put(ctx, artifactsapi.BundlePut{
			Repository: k.Repository, Path: k.Folder() + "/" + doc.Path, SHA256: doc.SHA256,
		})
		// The document is named as a file is: by its repository and path.
		repository, path, _ := strings.Cut(strings.TrimPrefix(doc.Path, documentsFolder+"/"), "/")
		switch {
		case errors.Is(err, artifactsapi.ErrNoContent):
			return &contentGone{file: model.VersionFile{SourceRepository: repository, Path: path}}
		case err != nil:
			return fmt.Errorf("store %s/%s of release bundle %s: %w", repository, path, k, err)
		}
	}
	return nil
}

// statement reads back the statement the version k was signed with.
func (s Snapshotter) statement(ctx context.Context, k model.VersionKey) (Statement, error) {
	st, _, err := storedStatement(ctx, s.Items, k)
	return st, err
}

// storedStatement reads back the statement the version k was signed with
// and the number of bytes of the envelope that holds it, which no record
// keeps. A version without the file is errNoStatement.
func storedStatement(ctx context.Context, items artifactsapi.BundleItems, k model.VersionKey) (Statement, int64, error) {
	r, err := items.Open(ctx, k.Repository, k.ManifestPath())
	if errors.Is(err, kernel.ErrNotFound) {
		return Statement{}, 0, fmt.Errorf("release bundle %s: %w", k, errNoStatement)
	}
	if err != nil {
		return Statement{}, 0, fmt.Errorf("open the statement of release bundle %s: %w", k, err)
	}
	raw, err := io.ReadAll(r)
	if cerr := r.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return Statement{}, 0, fmt.Errorf("read the statement of release bundle %s: %w", k, err)
	}
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return Statement{}, 0, fmt.Errorf("the stored statement of release bundle %s is no envelope: %w", k, err)
	}
	payload, err := base64.StdEncoding.DecodeString(env.Payload)
	if err != nil {
		return Statement{}, 0, fmt.Errorf("the stored statement of release bundle %s: %w", k, err)
	}
	st, err := ParseStatement(payload)
	if err != nil {
		return Statement{}, 0, fmt.Errorf("the stored statement of release bundle %s: %w", k, err)
	}
	return st, int64(len(raw)), nil
}

// put copies one file with its source's properties.
func (s Snapshotter) put(ctx context.Context, k model.VersionKey, f model.VersionFile) error {
	props := make(map[string][]string, len(f.Properties))
	for _, p := range f.Properties {
		props[p.Key] = append([]string{}, p.Values...)
	}
	err := s.Items.Put(ctx, artifactsapi.BundlePut{
		Repository: k.Repository, Path: f.StoredPath(k), SHA256: f.SHA256, Properties: props,
	})
	switch {
	case err == nil:
		return nil
	case errors.Is(err, artifactsapi.ErrNoContent):
		return &contentGone{file: f}
	default:
		return fmt.Errorf("store %s/%s of release bundle %s: %w", f.SourceRepository, f.Path, k, err)
	}
}

// collected ends a version one of whose files has no content left: it is
// marked FAILED with the file named, and its folder removed, the signed
// statement included, since a version that lacks a file it lists must not
// be read as one. Its record keeps its files, key name and digest, so the
// status read explains the failure. The work item fails for good: no retry
// brings content back.
func (s Snapshotter) collected(ctx context.Context, k model.VersionKey, gone *contentGone) error {
	s.log().WarnContext(ctx, "a release bundle's file content is gone; the version is FAILED",
		"repository", k.Repository, "bundle", k.Name, "version", k.Version,
		"source", gone.file.SourceRepository+"/"+gone.file.Path)
	err := s.Store.Tx(ctx, func(ctx context.Context) error {
		if err := s.markFailed(ctx, k, gone.Error(), gone.Error()); err != nil {
			return err
		}
		if err := s.Items.DeleteFolder(ctx, k.Repository, k.Folder()); err != nil {
			return fmt.Errorf("remove the folder of release bundle %s: %w", k, err)
		}
		return nil
	})
	switch {
	case errors.Is(err, errSettled):
		return nil
	case err != nil:
		return err //nolint:wrapcheck // the callback names its failures
	}
	return fmt.Errorf("%w: release bundle %s: %s", work.ErrPermanent, k, gone.Error())
}

// markFailed records the version FAILED with one message, unless it is no
// longer STARTED or a draft (errSettled). Only the status, the messages and
// the update time change. told is the text the failure is announced with,
// which is sent to other systems. The failure of a restore is not
// announced, since no event says that one began [I].
func (s Snapshotter) markFailed(ctx context.Context, k model.VersionKey, message, told string) error {
	cur, err := s.Store.Versions().GetForUpdate(ctx, k)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return errSettled
	case err != nil:
		return fmt.Errorf("read release bundle %s: %w", k, err)
	case !copying(cur.Status):
		return errSettled
	}
	change := events.VersionChange{Created: begun(cur), Draft: cur.Draft(), Message: told}
	if change.Draft {
		change.Created = cur.Created
	}
	cur.Status, cur.Messages, cur.Updated = model.VersionFailed, []string{message}, s.now()
	change.At = cur.Updated
	if err := s.Store.Versions().Update(ctx, cur); err != nil {
		return fmt.Errorf("fail release bundle %s: %w", k, err)
	}
	if _, restoring, err := s.restoring(ctx, cur); err != nil || restoring {
		return err
	}
	return events.EmitVersion(ctx, s.Store, releasesapi.ReleaseBundleV2Failed, cur, change) //nolint:wrapcheck // names the event
}

// Handle is the SnapshotKind handler. The queue parks an item after its
// last attempt and never runs it again, so a version must not be left
// STARTED then: when Run fails on the final attempt the version is marked
// FAILED with the error's text, as it is at once for collected content.
// Every STARTED version therefore ends COMPLETED or FAILED. The error may
// name a path on disk or a statement of the database, so the event does not
// repeat it.
func (s Snapshotter) Handle(ctx context.Context, item work.WorkItem) error {
	var req snapshotRequest
	if err := json.Unmarshal(item.Payload, &req); err != nil || req.Repository == "" || req.Name == "" || req.Version == "" {
		return fmt.Errorf("%w: snapshot request %q is not a release bundle version", work.ErrPermanent, item.Key)
	}
	k := model.VersionKey{Repository: req.Repository, Name: req.Name, Version: req.Version}
	runErr := s.Run(ctx, k)
	if runErr == nil || !item.FinalAttempt || errors.Is(runErr, work.ErrPermanent) {
		return runErr
	}
	err := s.Store.Tx(ctx, func(ctx context.Context) error {
		return s.markFailed(ctx, k, runErr.Error(), "Release Bundle "+k.String()+" could not be created")
	})
	if err != nil && !errors.Is(err, errSettled) {
		// The version stays STARTED: the item is parked with both errors.
		return errors.Join(runErr, err)
	}
	return runErr
}
