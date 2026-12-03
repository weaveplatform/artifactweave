package distribution

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"time"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
	"github.com/weaveplatform/artifactweave/internal/releases/core/events"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
	"github.com/weaveplatform/artifactweave/internal/releases/core/signing"
)

// ReceiveKind is the work queue kind that completes a received job once
// everything it needs has arrived, keyed by ReceiveKey. The string is in
// the queue table, so it never changes.
const ReceiveKind = "releases.receive-bundle"

// ReceiveKey is the ReceiveKind key of origin's job on stream. A stream
// name holds no space (federation's stream names are kind:rest), so the
// key splits back without ambiguity.
func ReceiveKey(origin, stream string) string { return origin + " " + stream }

// Enqueuer asks for work in the caller's transaction: the work queue.
type Enqueuer interface {
	Enqueue(ctx context.Context, kind, key string, payload []byte) error
}

// Receiver is the edge's side of distribution (decision 0023, "Transfer";
// DIST-03): it stages a job's entries until the job is complete, then
// verifies the manifest's signature against the trusted keys, checks the
// staged artifacts against it, places them, records the version as
// received and produces the status entry for the source.
//
// Apply, Publish, Pending, Outcome and Discard are releases/api's
// DistributionApplier and join the peer engine's transaction. The job
// completes in Run, the ReceiveKind work item, in a transaction of its own
// (see DistributionApplier).
type Receiver struct {
	Store port.Store
	// Keys verifies the manifest's signature: the trusted keys. Without
	// them every job fails verification.
	Keys signing.Verifier
	// Items holds staged content and places the artifacts under the
	// distribution marker; Repositories finds, and creates when the job
	// asks, their repositories.
	Items        artifactsapi.BundleItems
	Repositories artifactsapi.Repositories
	Work         Enqueuer
	// Transport, when set, carries each status entry back on the job's
	// stream, in the transaction that records it.
	Transport releasesapi.DistributionTransport
	// ExportArchive names a version's export archive (bundlev1's export
	// directory and file name). A remote delete removes it once the
	// version's record is gone, as every version delete does; nil leaves
	// archives alone.
	ExportArchive func(name, version string) string
	Now           func() time.Time
	Log           *slog.Logger
}

var _ releasesapi.DistributionApplier = (*Receiver)(nil)

func (r *Receiver) now() time.Time {
	if r.Now == nil {
		return time.Now().UTC()
	}
	return r.Now().UTC()
}

func (r *Receiver) log() *slog.Logger {
	if r.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return r.Log
}

// Apply stages origin's entry on stream (DistributionApplier.Apply).
func (r *Receiver) Apply(ctx context.Context, origin, stream string, e releasesapi.Entry, held bool) error {
	switch e.Type {
	case releasesapi.EntryManifest, releasesapi.EntryArtifact, releasesapi.EntryComplete, releasesapi.EntryAbort,
		releasesapi.EntryDelete:
	default:
		// The edge's own status entries, and types a later version adds.
		return nil
	}
	return r.Store.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // the callback names its failures
		if done, err := r.finished(ctx, origin, stream); err != nil || done {
			// A finished job's redelivered entry changes nothing.
			return err
		}
		switch e.Type {
		case releasesapi.EntryManifest:
			return r.stageManifest(ctx, origin, stream, e)
		case releasesapi.EntryArtifact:
			return r.stageArtifact(ctx, origin, stream, e, held)
		case releasesapi.EntryComplete:
			return r.stageComplete(ctx, origin, stream, e)
		case releasesapi.EntryDelete:
			return r.stageDelete(ctx, origin, stream, e)
		default:
			return r.abort(ctx, origin, stream, e)
		}
	})
}

// finished reports whether origin's job on stream has a receipt. It locks
// the staged job first: a completion that commits meanwhile removes the
// staging and writes the receipt together, so a caller that waited on the
// lock reads the receipt and does not record a second outcome over it.
func (r *Receiver) finished(ctx context.Context, origin, stream string) (bool, error) {
	if _, err := r.Store.Received().Staged(ctx, origin, stream); err != nil && !errors.Is(err, kernel.ErrNotFound) {
		return false, fmt.Errorf("staged job of %s: %w", stream, err)
	}
	_, err := r.Store.Received().Receipt(ctx, origin, stream)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, kernel.ErrNotFound):
		return false, nil
	}
	return false, fmt.Errorf("receipt of %s: %w", stream, err)
}

// staged returns origin's staged job on stream, a new one when none is.
func (r *Receiver) staged(ctx context.Context, origin, stream string) (model.StagedBundle, error) {
	b, err := r.Store.Received().Staged(ctx, origin, stream)
	if errors.Is(err, kernel.ErrNotFound) {
		return model.StagedBundle{Origin: origin, Stream: stream}, nil
	}
	if err != nil {
		return b, fmt.Errorf("staged job of %s: %w", stream, err)
	}
	return b, nil
}

func (r *Receiver) putStaged(ctx context.Context, b model.StagedBundle) error {
	b.Updated = r.now()
	if err := r.Store.Received().PutStaged(ctx, b); err != nil {
		return fmt.Errorf("stage job of %s: %w", b.Stream, err)
	}
	return nil
}

func (r *Receiver) stageManifest(ctx context.Context, origin, stream string, e releasesapi.Entry) error {
	var m releasesapi.ManifestEntry
	if err := releasesapi.Decode(e, &m); err != nil {
		return err //nolint:wrapcheck // Decode names the entry
	}
	b, err := r.staged(ctx, origin, stream)
	if err != nil {
		return err
	}
	b.TrackerID, b.Name, b.Version = m.TrackerID, m.Name, m.Version
	b.Manifest, b.Signature, b.ManifestJWS = m.Manifest, []byte(m.Signature), m.JWS
	b.Description, b.Notes = m.Description, model.ReleaseNotes{}
	if m.ReleaseNotes != nil {
		b.Notes = model.ReleaseNotes{Syntax: m.ReleaseNotes.Syntax, Content: m.ReleaseNotes.Content}
	}
	b.AutoCreate, b.SourceArtifactoryID = m.AutoCreateMissingRepositories, m.SourceArtifactoryID
	if err := r.putStaged(ctx, b); err != nil {
		return err
	}
	return r.ready(ctx, origin, stream)
}

func (r *Receiver) stageArtifact(ctx context.Context, origin, stream string, e releasesapi.Entry, held bool) error {
	var a releasesapi.ArtifactEntry
	if err := releasesapi.Decode(e, &a); err != nil {
		return err //nolint:wrapcheck // Decode names the entry
	}
	if a.Repository == "" || strings.Trim(a.Path, "/") == "" || a.SHA256 == "" ||
		e.BlobSHA256 != a.SHA256 || e.BlobSize != a.Size {
		return fmt.Errorf("artifact entry %s/%s: a repository, a path and the entry's content are required: %w",
			a.Repository, a.Path, kernel.ErrInvalid)
	}
	b, err := r.staged(ctx, origin, stream)
	if err != nil {
		return err
	}
	if b.Updated.IsZero() {
		// The artifact arrived ahead of the manifest: the job needs a row
		// for its artifacts to belong to.
		if err := r.putStaged(ctx, b); err != nil {
			return err
		}
	}
	next := model.StagedArtifact{
		Origin: origin, Stream: stream, Repository: a.Repository, Path: strings.Trim(a.Path, "/"),
		PackageType: a.PackageType, Props: props(a.Properties),
		Checksums: kernel.Checksums{SHA256: a.SHA256, SHA1: a.SHA1, MD5: a.MD5}, Size: a.Size,
	}
	prev, err := r.stagedArtifact(ctx, next)
	if err != nil {
		return err
	}
	switch {
	case prev != nil && prev.Held && prev.Checksums.SHA256 == next.Checksums.SHA256 && prev.Size == next.Size:
		// A redelivery of what is held: the reference stays the one taken.
		next.Held = true
	default:
		if prev != nil && prev.Held {
			if err := r.release(ctx, *prev); err != nil {
				return err
			}
		}
		if held {
			if err := r.hold(ctx, next); err != nil {
				return err
			}
			next.Held = true
		}
	}
	if err := r.Store.Received().StageArtifact(ctx, next); err != nil {
		return fmt.Errorf("stage %s/%s: %w", next.Repository, next.Path, err)
	}
	return r.ready(ctx, origin, stream)
}

// stagedArtifact returns the artifact staged at a's place in its job, nil
// when there is none.
func (r *Receiver) stagedArtifact(ctx context.Context, a model.StagedArtifact) (*model.StagedArtifact, error) {
	all, err := r.Store.Received().StagedArtifacts(ctx, a.Origin, a.Stream)
	if err != nil {
		return nil, fmt.Errorf("staged artifacts of %s: %w", a.Stream, err)
	}
	for _, s := range all {
		if s.Repository == a.Repository && s.Path == a.Path {
			return &s, nil
		}
	}
	return nil, nil //nolint:nilnil // none staged is a nil artifact
}

func (r *Receiver) hold(ctx context.Context, a model.StagedArtifact) error {
	err := r.Items.Hold(ctx, artifactsapi.BundleContent{
		SHA256: a.Checksums.SHA256, SHA1: a.Checksums.SHA1, MD5: a.Checksums.MD5, Size: a.Size,
	})
	if err != nil {
		return fmt.Errorf("hold the content of %s/%s: %w", a.Repository, a.Path, err)
	}
	return nil
}

func (r *Receiver) release(ctx context.Context, a model.StagedArtifact) error {
	if err := r.Items.Release(ctx, a.Checksums.SHA256); err != nil {
		return fmt.Errorf("release the content of %s/%s: %w", a.Repository, a.Path, err)
	}
	return nil
}

func (r *Receiver) stageComplete(ctx context.Context, origin, stream string, e releasesapi.Entry) error {
	var c releasesapi.CompleteEntry
	if err := releasesapi.Decode(e, &c); err != nil {
		return err //nolint:wrapcheck // Decode names the entry
	}
	b, err := r.staged(ctx, origin, stream)
	if err != nil {
		return err
	}
	b.Completed, b.ArtifactCount, b.ManifestSHA256 = true, c.ArtifactCount, c.ManifestSHA256
	if err := r.putStaged(ctx, b); err != nil {
		return err
	}
	return r.ready(ctx, origin, stream)
}

// stageDelete stages a remote delete job (DIST-06): the version its entry
// names, removed once the complete entry arrives.
func (r *Receiver) stageDelete(ctx context.Context, origin, stream string, e releasesapi.Entry) error {
	var d releasesapi.DeleteEntry
	if err := releasesapi.Decode(e, &d); err != nil {
		return err //nolint:wrapcheck // Decode names the entry
	}
	if d.Name == "" || d.Version == "" {
		return fmt.Errorf("delete entry on %s: a name and a version are required: %w", stream, kernel.ErrInvalid)
	}
	b, err := r.staged(ctx, origin, stream)
	if err != nil {
		return err
	}
	// A redelivered delete entry finds the job already staged as a delete,
	// which started once.
	first := !b.Remove
	b.TrackerID, b.Name, b.Version, b.Remove = d.TrackerID, d.Name, d.Version, true
	if err := r.putStaged(ctx, b); err != nil {
		return err
	}
	if first {
		if err := r.emit(ctx, releasesapi.ArtifactoryBundleDeleteStarted, b, "", r.now()); err != nil {
			return err
		}
	}
	return r.ready(ctx, origin, stream)
}

// ready asks for the job's completion once its manifest and complete entry
// arrived and as many artifacts as complete counts are staged and held. A
// job with more artifacts than that is ready too, and fails verification.
// A remote delete is ready once its delete and complete entries arrived.
func (r *Receiver) ready(ctx context.Context, origin, stream string) error {
	b, err := r.Store.Received().Staged(ctx, origin, stream)
	if err != nil {
		return fmt.Errorf("staged job of %s: %w", stream, err)
	}
	if b.Remove && b.Completed {
		return r.enqueue(ctx, origin, stream)
	}
	if len(b.Manifest) == 0 || !b.Completed {
		return nil
	}
	arts, err := r.Store.Received().StagedArtifacts(ctx, origin, stream)
	if err != nil {
		return fmt.Errorf("staged artifacts of %s: %w", stream, err)
	}
	if len(arts) < b.ArtifactCount || slices.ContainsFunc(arts, func(a model.StagedArtifact) bool { return !a.Held }) {
		return nil
	}
	return r.enqueue(ctx, origin, stream)
}

// enqueue asks for the completion of origin's job on stream.
func (r *Receiver) enqueue(ctx context.Context, origin, stream string) error {
	payload, err := json.Marshal(receiveItem{Origin: origin, Stream: stream})
	if err != nil {
		return fmt.Errorf("encode the completion of %s: %w", stream, err)
	}
	if err := r.Work.Enqueue(ctx, ReceiveKind, ReceiveKey(origin, stream), payload); err != nil {
		return fmt.Errorf("ask for the completion of %s: %w", stream, err)
	}
	return nil
}

// receiveItem is the ReceiveKind work item's payload.
type receiveItem struct {
	Origin string `json:"origin"`
	Stream string `json:"stream"`
}

// abort discards the job's staging and records it Failed with
// GeneralAborted, in the engine's transaction: nothing is placed, so
// nothing needs a transaction of its own.
func (r *Receiver) abort(ctx context.Context, origin, stream string, e releasesapi.Entry) error {
	var a releasesapi.AbortEntry
	if err := releasesapi.Decode(e, &a); err != nil {
		return err //nolint:wrapcheck // Decode names the entry
	}
	return r.finish(ctx, origin, stream, &refusal{general: releasesapi.GeneralAborted}, nil)
}

// Publish marks the artifacts waiting for sha256 of size as held
// (DistributionApplier.Publish).
func (r *Receiver) Publish(ctx context.Context, stream, sha256 string, size int64) error {
	return r.Store.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // the callback names its failures
		waiting, err := r.Store.Received().WaitingOn(ctx, stream, sha256)
		if err != nil {
			return fmt.Errorf("artifacts of %s waiting for %s: %w", stream, sha256, err)
		}
		var origins []string
		for _, a := range waiting {
			if a.Size != size {
				continue
			}
			if err := r.hold(ctx, a); err != nil {
				return err
			}
			a.Held = true
			if err := r.Store.Received().StageArtifact(ctx, a); err != nil {
				return fmt.Errorf("stage %s/%s: %w", a.Repository, a.Path, err)
			}
			if !slices.Contains(origins, a.Origin) {
				origins = append(origins, a.Origin)
			}
		}
		for _, origin := range origins {
			if err := r.ready(ctx, origin, stream); err != nil {
				return err
			}
		}
		return nil
	})
}

// Pending lists the sizes the artifacts waiting for sha256 declare
// (DistributionApplier.Pending).
func (r *Receiver) Pending(ctx context.Context, stream, sha256 string) ([]int64, error) {
	waiting, err := r.Store.Received().WaitingOn(ctx, stream, sha256)
	if err != nil {
		return nil, fmt.Errorf("artifacts of %s waiting for %s: %w", stream, sha256, err)
	}
	sizes := make([]int64, 0, len(waiting))
	for _, a := range waiting {
		sizes = append(sizes, a.Size)
	}
	slices.Sort(sizes)
	return slices.Compact(sizes), nil
}

// Outcome returns the finished job's status entry
// (DistributionApplier.Outcome).
func (r *Receiver) Outcome(ctx context.Context, origin, stream string) (releasesapi.StatusEntry, bool, error) {
	rc, err := r.Store.Received().Receipt(ctx, origin, stream)
	if errors.Is(err, kernel.ErrNotFound) {
		return releasesapi.StatusEntry{}, false, nil
	}
	if err != nil {
		return releasesapi.StatusEntry{}, false, fmt.Errorf("receipt of %s: %w", stream, err)
	}
	return statusOf(rc), true, nil
}

// Discard forgets the job (DistributionApplier.Discard).
func (r *Receiver) Discard(ctx context.Context, origin, stream string) error {
	return r.Store.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // the callback names its failures
		if err := r.clear(ctx, origin, stream); err != nil {
			return err
		}
		if err := r.Store.Received().DeleteReceipt(ctx, origin, stream); err != nil {
			return fmt.Errorf("forget the receipt of %s: %w", stream, err)
		}
		return nil
	})
}

// Expire fails origin's unfinished job on stream with GeneralLost
// (DistributionApplier.Expire): its staging and content references go,
// and its status entry is appended, so a source that still waits on the
// job ends it. A receive work item asked for earlier finds nothing staged
// and does nothing.
func (r *Receiver) Expire(ctx context.Context, origin, stream string) error {
	return r.Store.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // the callback names its failures
		if done, err := r.finished(ctx, origin, stream); err != nil || done {
			return err
		}
		r.log().WarnContext(ctx, "distribution job idle past the retention window: it fails",
			"origin", origin, "stream", stream)
		return r.finish(ctx, origin, stream, &refusal{general: releasesapi.GeneralLost}, nil)
	})
}

// Jobs lists the jobs this edge has staged or holds a receipt of
// (DistributionApplier.Jobs).
func (r *Receiver) Jobs(ctx context.Context) ([]releasesapi.ReceivedJob, error) {
	jobs, err := r.Store.Received().Jobs(ctx)
	if err != nil {
		return nil, fmt.Errorf("received jobs: %w", err)
	}
	out := make([]releasesapi.ReceivedJob, 0, len(jobs))
	for _, j := range jobs {
		out = append(out, releasesapi.ReceivedJob{Origin: j.Origin, Stream: j.Stream})
	}
	return out, nil
}

// clear releases the job's held content and removes its staging.
func (r *Receiver) clear(ctx context.Context, origin, stream string) error {
	arts, err := r.Store.Received().StagedArtifacts(ctx, origin, stream)
	if err != nil {
		return fmt.Errorf("staged artifacts of %s: %w", stream, err)
	}
	for _, a := range arts {
		if a.Held {
			if err := r.release(ctx, a); err != nil {
				return err
			}
		}
	}
	if err := r.Store.Received().ClearStaging(ctx, origin, stream); err != nil {
		return fmt.Errorf("clear the staging of %s: %w", stream, err)
	}
	return nil
}

// statusOf is the status entry a receipt records.
func statusOf(rc model.BundleReceipt) releasesapi.StatusEntry {
	s := releasesapi.StatusEntry{
		V: releasesapi.PayloadVersion, Status: releasesapi.StatusFailed, GeneralError: rc.GeneralError,
		FileErrors: rc.FileErrors, TotalFiles: rc.TotalFiles, TotalBytes: rc.TotalBytes,
		DistributedFiles: rc.DistributedFiles, DistributedBytes: rc.DistributedBytes,
	}
	if rc.Status == model.ImportCompleted {
		s.Status = releasesapi.StatusCompleted
	}
	return s
}

// refusal is a job's failure: the general error and per-file errors its
// status entry reports. Every refusal is final; the source does not retry.
type refusal struct {
	general string
	files   []string
	cause   error
}

func (e *refusal) Error() string {
	if e.cause != nil {
		return e.general + ": " + e.cause.Error()
	}
	return e.general
}

func (e *refusal) Unwrap() error { return e.cause }

// Run completes the job its ReceiveKind item names. A refusal, or any
// failure on the item's final attempt, is recorded as the job's Failed
// outcome; another failure is returned, and the queue runs the item again.
func (r *Receiver) Run(ctx context.Context, it work.WorkItem) error {
	var p receiveItem
	if err := json.Unmarshal(it.Payload, &p); err != nil || p.Origin == "" || p.Stream == "" {
		r.log().WarnContext(ctx, "release bundle receive item unreadable", "key", it.Key)
		return nil
	}
	err := r.complete(ctx, p.Origin, p.Stream)
	if err == nil {
		return nil
	}
	var ref *refusal
	if !errors.As(err, &ref) {
		if !it.FinalAttempt {
			return err
		}
		// The general error is the job's kind's, which the staged job
		// tells once it is read below.
		ref = &refusal{cause: err}
	}
	r.log().WarnContext(ctx, "received release bundle failed", "origin", p.Origin, "stream", p.Stream, "error", err)
	return r.Store.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // the callback names its failures
		// Staged locks the job; a job finished or discarded meanwhile is
		// staged no more, and its outcome stays as recorded.
		b, err := r.Store.Received().Staged(ctx, p.Origin, p.Stream)
		if errors.Is(err, kernel.ErrNotFound) {
			return nil
		} else if err != nil {
			return fmt.Errorf("staged job of %s: %w", p.Stream, err)
		}
		if ref.general == "" {
			ref.general = releasesapi.GeneralPlacement
			if b.Remove {
				ref.general = releasesapi.GeneralRemoval
			}
		}
		return r.finish(ctx, p.Origin, p.Stream, ref, nil)
	})
}

// complete verifies, places and records the job in one transaction. It
// returns a *refusal for a job that fails and any other error for a
// failure a retry may clear; either rolls every placement back.
func (r *Receiver) complete(ctx context.Context, origin, stream string) error {
	return r.Store.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // the callback names its failures
		b, err := r.Store.Received().Staged(ctx, origin, stream)
		if errors.Is(err, kernel.ErrNotFound) {
			// Finished, aborted or discarded since the item was asked for.
			return nil
		}
		if err != nil {
			return fmt.Errorf("staged job of %s: %w", stream, err)
		}
		if b.Remove {
			return r.remove(ctx, b)
		}
		arts, err := r.Store.Received().StagedArtifacts(ctx, origin, stream)
		if err != nil {
			return fmt.Errorf("staged artifacts of %s: %w", stream, err)
		}
		m, err := r.verify(ctx, b, arts)
		if err != nil {
			return err
		}
		placed, err := r.place(ctx, b, arts, m)
		if err != nil {
			return err
		}
		if err := r.record(ctx, b, placed); err != nil {
			return err
		}
		return r.finish(ctx, origin, stream, nil, nil)
	})
}

// remove completes a remote delete job (DIST-06): it removes the received
// version's files through BundleItems, which marks the deletes as the
// distribution's so an edge's read-only repositories admit them, keeping
// each file another received version also lists [I], then the version's
// record. A version this edge does not hold completes without change; one
// it created itself, rather than received, is refused.
func (r *Receiver) remove(ctx context.Context, b model.StagedBundle) error {
	got, err := r.Store.Bundles().GetForUpdate(ctx, b.Name, b.Version)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return r.finish(ctx, b.Origin, b.Stream, nil, &tally{})
	case err != nil:
		return fmt.Errorf("release bundle %s/%s: %w", b.Name, b.Version, err)
	case got.Origin != model.BundleReceived:
		return &refusal{general: fmt.Sprintf(releasesapi.GeneralNotReceived, b.Name, b.Version)}
	}
	arts, err := r.Store.Bundles().Artifacts(ctx, b.Name, b.Version)
	if err != nil {
		return fmt.Errorf("artifacts of %s/%s: %w", b.Name, b.Version, err)
	}
	shared, err := r.Store.Bundles().SharedPaths(ctx, b.Name, b.Version, model.BundleReceived)
	if err != nil {
		return fmt.Errorf("shared paths of %s/%s: %w", b.Name, b.Version, err)
	}
	var t tally
	var folders []string
	for _, a := range arts {
		t.files++
		t.bytes += a.Size
		if slices.Contains(shared, a.TargetPath) {
			continue
		}
		repository, path, _ := strings.Cut(a.TargetPath, "/")
		if err := r.Items.Delete(ctx, repository, path); err != nil {
			return removalFailed(a.TargetPath, err)
		}
		if parent, _, _, err := kernel.SplitItemPath(path); err == nil && parent != kernel.RootPath {
			folders = append(folders, repository+"/"+parent)
		}
	}
	// Removing a file leaves its folders behind, so a version's tree would
	// stay as empty folders. Each prune stops at a folder that still holds
	// something, a shared file or another version's, so it never takes
	// more than the delete emptied.
	slices.Sort(folders)
	for _, f := range slices.Compact(folders) {
		repository, path, _ := strings.Cut(f, "/")
		if err := r.Items.PruneFolder(ctx, repository, path); err != nil {
			return removalFailed(f, err)
		}
	}
	if err := r.Store.Bundles().Delete(ctx, b.Name, b.Version); err != nil {
		return fmt.Errorf("remove release bundle %s/%s: %w", b.Name, b.Version, err)
	}
	if r.ExportArchive != nil {
		// After the commit: a removal that rolls back keeps the export
		// record, whose archive must still be there.
		file := r.ExportArchive(b.Name, b.Version)
		r.Store.AfterCommit(ctx, func() { _ = os.Remove(file) })
	}
	return r.finish(ctx, b.Origin, b.Stream, nil, &t)
}

// removalFailed is a remote delete's failure to remove the item at
// target: a transient one is retried, any other fails the job.
func removalFailed(target string, err error) error {
	if transient(err) {
		return fmt.Errorf("remove %s: %w", target, err)
	}
	return &refusal{general: releasesapi.GeneralRemoval, files: []string{target + ": " + err.Error()}, cause: err}
}

// tally is a remote delete's file and byte count, which its receipt
// reports in place of the staged artifacts a distribution counts.
type tally struct{ files, bytes int64 }

// verify checks the staged job against its manifest: the signature against
// the trusted keys, then the complete entry's digest, then the artifact list
// by target path, SHA-256 and properties. A manifest altered in transit
// fails the signature first, so its reason names the verification.
func (r *Receiver) verify(ctx context.Context, b model.StagedBundle, arts []model.StagedArtifact) (signing.Manifest, error) {
	var m signing.Manifest
	if _, err := signing.Check(ctx, r.Keys, b.Manifest, b.Signature); errors.Is(err, kernel.ErrInvalid) {
		return m, &refusal{general: releasesapi.GeneralSignature, cause: err}
	} else if err != nil {
		return m, fmt.Errorf("verify the manifest of %s: %w", b.Stream, err)
	}
	if signing.Digest(b.Manifest) != b.ManifestSHA256 {
		return m, &refusal{general: releasesapi.GeneralManifestChecksum}
	}
	dec := json.NewDecoder(bytes.NewReader(b.Manifest))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil || m.Name != b.Name || m.Version != b.Version {
		return m, &refusal{
			general: releasesapi.GeneralManifestMismatch,
			files:   []string{"the manifest does not name " + b.Name + "/" + b.Version},
		}
	}
	staged := make(map[string]model.StagedArtifact, len(arts))
	for _, a := range arts {
		staged[a.Repository+"/"+a.Path] = a
	}
	var files []string
	listed := map[string]bool{}
	for _, ma := range m.Artifacts {
		listed[ma.TargetRepoPath] = true
		a, ok := staged[ma.TargetRepoPath]
		switch {
		case !ok:
			files = append(files, ma.TargetRepoPath+": not received")
		case a.Checksums.SHA256 != ma.Checksum:
			files = append(files, ma.TargetRepoPath+": checksum differs from the manifest")
		case !sameProps(a.Props, ma.Props):
			files = append(files, ma.TargetRepoPath+": properties differ from the manifest")
		}
	}
	for _, a := range arts {
		if p := a.Repository + "/" + a.Path; !listed[p] {
			files = append(files, p+": not in the manifest")
		}
	}
	if len(files) == 0 && (len(arts) != b.ArtifactCount || len(m.Artifacts) != b.ArtifactCount) {
		files = append(files, fmt.Sprintf("%d artifacts received, %d listed and %d sent",
			len(arts), len(m.Artifacts), b.ArtifactCount))
	}
	if len(files) > 0 {
		slices.Sort(files)
		return m, &refusal{general: releasesapi.GeneralManifestMismatch, files: files}
	}
	return m, nil
}

// place puts every staged artifact at its target path under the
// distribution marker, with the signed manifest's properties, creating
// missing repositories when the job asks. It returns the bundle's artifact
// list as the received version records it.
func (r *Receiver) place(
	ctx context.Context, b model.StagedBundle, arts []model.StagedArtifact, m signing.Manifest,
) ([]model.BundleArtifact, error) {
	if err := r.repositories(ctx, b, arts); err != nil {
		return nil, err
	}
	byPath := make(map[string]signing.ManifestArtifact, len(m.Artifacts))
	for _, ma := range m.Artifacts {
		byPath[ma.TargetRepoPath] = ma
	}
	out := make([]model.BundleArtifact, 0, len(arts))
	for _, a := range arts {
		ma := byPath[a.Repository+"/"+a.Path]
		err := r.Items.Put(ctx, artifactsapi.BundlePut{
			Repository: a.Repository, Path: a.Path, SHA256: a.Checksums.SHA256, Properties: propMap(ma.Props),
		})
		if err != nil {
			if transient(err) {
				return nil, fmt.Errorf("place %s/%s: %w", a.Repository, a.Path, err)
			}
			return nil, &refusal{
				general: releasesapi.GeneralPlacement,
				files:   []string{a.Repository + "/" + a.Path + ": " + err.Error()}, cause: err,
			}
		}
		out = append(out, model.BundleArtifact{
			SourcePath: ma.SourceRepoPath, TargetPath: ma.TargetRepoPath, Checksums: a.Checksums,
			Size: a.Size, Props: ma.Props,
		})
	}
	return out, nil
}

// repositories makes sure every target repository exists: a missing one
// is created as a local repository of its first artifact's package type
// when the job asks [I] (generic when the entry names none), and fails the
// job otherwise.
func (r *Receiver) repositories(ctx context.Context, b model.StagedBundle, arts []model.StagedArtifact) error {
	var existing []repo.Config
	seen := map[string]bool{}
	for _, a := range arts {
		if seen[a.Repository] {
			continue
		}
		seen[a.Repository] = true
		_, err := r.Repositories.Get(ctx, a.Repository)
		switch {
		case err == nil:
			continue
		case !errors.Is(err, kernel.ErrNotFound):
			return fmt.Errorf("repository %s: %w", a.Repository, err)
		case !b.AutoCreate:
			return &refusal{general: fmt.Sprintf(releasesapi.GeneralMissingRepo, a.Repository)}
		}
		if existing == nil {
			if existing, err = r.Repositories.List(ctx, artifactsapi.RepoFilter{}); err != nil {
				return fmt.Errorf("list repositories: %w", err)
			}
		}
		c, err := r.Repositories.PrepareCreate(repo.Config{
			Key: a.Repository, Class: repo.Local, PackageType: repo.PackageType(a.PackageType),
		}, existing)
		if err == nil {
			err = r.Repositories.Create(ctx, c)
		}
		if err != nil {
			if transient(err) {
				return fmt.Errorf("create repository %s: %w", a.Repository, err)
			}
			return &refusal{
				general: fmt.Sprintf(releasesapi.GeneralMissingRepo, a.Repository),
				files:   []string{a.Repository + ": " + err.Error()}, cause: err,
			}
		}
		existing = append(existing, c)
	}
	return nil
}

// record stores the received version: its record with the manifest's
// digest, signature and JWS and the source's id, created at receipt, and
// its artifact list. A version already received with the same manifest is
// kept as it is, its artifacts having been placed again; any other version
// of that name and version refuses the job.
func (r *Receiver) record(ctx context.Context, b model.StagedBundle, arts []model.BundleArtifact) error {
	digest := signing.Digest(b.Manifest)
	got, err := r.Store.Bundles().Get(ctx, b.Name, b.Version)
	switch {
	case err == nil && got.Origin == model.BundleReceived && got.ManifestSHA256 == digest:
		return nil
	case err == nil:
		return &refusal{general: fmt.Sprintf(releasesapi.GeneralExists, b.Name, b.Version)}
	case !errors.Is(err, kernel.ErrNotFound):
		return fmt.Errorf("release bundle %s/%s: %w", b.Name, b.Version, err)
	}
	now := r.now()
	rb := model.ReleaseBundle{
		Name: b.Name, Version: b.Version, Description: b.Description, Notes: b.Notes,
		State: model.BundleSigned, Origin: model.BundleReceived, Created: now, SignedAt: now,
		Signature: b.Signature, ManifestSHA256: digest, ManifestJWS: b.ManifestJWS,
		SourceArtifactoryID: b.SourceArtifactoryID,
	}
	if err := r.Store.Bundles().Create(ctx, rb, arts); err != nil {
		return fmt.Errorf("record release bundle %s/%s: %w", b.Name, b.Version, err)
	}
	return nil
}

// finish ends the job: its held content released, its staging cleared,
// its receipt recorded, Completed when ref is nil and Failed with ref's
// reasons otherwise, and its status entry appended to the stream when a
// transport is bound, all in ctx's transaction. counted, when set, is a
// remote delete's count, which replaces the staged artifacts'.
func (r *Receiver) finish(ctx context.Context, origin, stream string, ref *refusal, counted *tally) error {
	b, err := r.staged(ctx, origin, stream)
	if err != nil {
		return err
	}
	arts, err := r.Store.Received().StagedArtifacts(ctx, origin, stream)
	if err != nil {
		return fmt.Errorf("staged artifacts of %s: %w", stream, err)
	}
	rc := model.BundleReceipt{
		Origin: origin, Stream: stream, Status: model.ImportCompleted, TrackerID: b.TrackerID,
		BundleName: b.Name, BundleVersion: b.Version, TotalFiles: int64(len(arts)), Finished: r.now(),
	}
	for _, a := range arts {
		rc.TotalBytes += a.Size
	}
	if counted != nil {
		rc.TotalFiles, rc.TotalBytes = counted.files, counted.bytes
	}
	if ref == nil {
		rc.DistributedFiles, rc.DistributedBytes = rc.TotalFiles, rc.TotalBytes
	} else {
		rc.Status, rc.GeneralError, rc.FileErrors = model.ImportFailed, ref.general, ref.files
	}
	if err := r.clear(ctx, origin, stream); err != nil {
		return err
	}
	if err := r.Store.Received().PutReceipt(ctx, rc); err != nil {
		return fmt.Errorf("record the receipt of %s: %w", stream, err)
	}
	if err := r.ended(ctx, b, rc); err != nil {
		return err
	}
	if r.Transport == nil {
		return nil
	}
	e, err := releasesapi.NewEntry(releasesapi.EntryStatus, statusOf(rc))
	if err != nil {
		return err //nolint:wrapcheck // NewEntry names the entry
	}
	if err := r.Transport.Append(ctx, stream, e); err != nil {
		return fmt.Errorf("append the status of %s: %w", stream, err)
	}
	return nil
}

// ended stages the edge's event of the job its receipt rc ends, written
// once since a finished job's entries change nothing: received for a
// distribution placed, delete_completed or delete_failed for a remote
// delete. A distribution that failed or was aborted placed nothing, so
// the edge records no event of it.
func (r *Receiver) ended(ctx context.Context, b model.StagedBundle, rc model.BundleReceipt) error {
	var topic string
	switch {
	case b.Remove && rc.Status == model.ImportCompleted:
		topic = releasesapi.ArtifactoryBundleDeleteCompleted
	case b.Remove:
		topic = releasesapi.ArtifactoryBundleDeleteFailed
	case rc.Status == model.ImportCompleted:
		topic = releasesapi.ArtifactoryBundleReceived
	default:
		return nil
	}
	return r.emit(ctx, topic, b, rc.GeneralError, rc.Finished)
}

// emit stages an artifactory_release_bundle event of the job b.
func (r *Receiver) emit(ctx context.Context, topic string, b model.StagedBundle, general string, at time.Time) error {
	//nolint:wrapcheck // Emit names the topic
	return events.Emit(ctx, r.Store, topic, events.TrackerKey(b.TrackerID, b.Origin), at, releasesapi.ArtifactoryBundleEvent{
		EventMetadata: events.Metadata(ctx, "", at),
		Bundle:        releasesapi.EventBundle{Name: b.Name, Version: b.Version},
		TrackerID:     b.TrackerID, Source: b.Origin, Error: general,
	})
}

// transient reports a failure a later run may not meet again: the store's
// or the context's. Every other refusal (a repository, path or content the
// artifacts module will not take, a format's refusal) is the job's.
func transient(err error) bool {
	return errors.Is(err, kernel.ErrStore) || errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded)
}

// props is an artifact entry's properties in the model's form, sorted by
// key with each key's values sorted, as the canonical manifest holds them.
func props(in []releasesapi.Property) []model.PropertyValues {
	if len(in) == 0 {
		return nil
	}
	out := make([]model.PropertyValues, 0, len(in))
	for _, p := range in {
		out = append(out, model.PropertyValues{Key: p.Key, Values: append([]string{}, p.Values...)})
	}
	return sortedProps(out)
}

func sortedProps(in []model.PropertyValues) []model.PropertyValues {
	out := make([]model.PropertyValues, 0, len(in))
	for _, p := range in {
		v := append([]string{}, p.Values...)
		slices.Sort(v)
		out = append(out, model.PropertyValues{Key: p.Key, Values: v})
	}
	slices.SortStableFunc(out, func(x, y model.PropertyValues) int { return cmp.Compare(x.Key, y.Key) })
	return out
}

// sameProps compares two property lists as the canonical manifest would
// write them.
func sameProps(a, b []model.PropertyValues) bool {
	return slices.EqualFunc(sortedProps(a), sortedProps(b), func(x, y model.PropertyValues) bool {
		return x.Key == y.Key && slices.Equal(x.Values, y.Values)
	})
}

// propMap is a property list as BundlePut takes it.
func propMap(in []model.PropertyValues) map[string][]string {
	out := make(map[string][]string, len(in))
	for _, p := range in {
		out[p.Key] = append(out[p.Key], p.Values...)
	}
	return out
}
