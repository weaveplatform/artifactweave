package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	evidenceapi "github.com/weaveplatform/artifactweave/internal/evidence/api"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/facts"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/port"
	"github.com/weaveplatform/artifactweave/internal/evidence/core/register"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/events"
)

// Consumer names the module's position in the event stream. It is stored:
// renaming it starts a new position at the stream's retained floor and
// leaves the old one holding events back from pruning.
const Consumer = "evidence.lifecycle"

// Files is the part of artifactsapi.EvidenceFiles the index is kept by: an
// evidence file's present state, its content for the judge, and the write
// of the one property this member decides itself, the verdict.
type Files interface {
	File(ctx context.Context, repository, path string) (artifactsapi.EvidenceFile, error)
	Open(ctx context.Context, repository, path string) (io.ReadCloser, error)
	SetProperties(ctx context.Context, repository, path string, set map[string][]string) error
}

// Enqueuer asks for a judgement in the transaction of the event that
// found it owed: work.Queue.
type Enqueuer interface {
	Enqueue(ctx context.Context, kind, key string, payload []byte) error
}

// Subscriber is the event bus (events.Bus).
type Subscriber interface {
	Subscribe(topic, consumer string, handler events.Handler) error
}

// Reconciler makes the evidence index say what the evidence files say.
type Reconciler struct {
	Store port.Store
	Files Files
	// Log takes the files that cannot be read as records; nil is
	// slog.Default.
	Log *slog.Logger
	// Work takes the documents this member has yet to judge (JudgeKind).
	// Nil judges nothing: a document without a verdict then has a record
	// only when one this member holds lends it its verdict.
	Work Enqueuer
}

// Subscribe registers the reconciler for artifactsapi.EvidenceFileChanged.
func (r Reconciler) Subscribe(bus Subscriber) error {
	if err := bus.Subscribe(artifactsapi.EvidenceFileChanged, Consumer, r.consume); err != nil {
		return fmt.Errorf("evidence: subscribe to %s: %w", artifactsapi.EvidenceFileChanged, err)
	}
	return nil
}

func (r Reconciler) log() *slog.Logger {
	if r.Log == nil {
		return slog.Default()
	}
	return r.Log
}

// consume handles one event inside the bus's transaction, which also
// acknowledges it: the record changes and the position advances together.
func (r Reconciler) consume(ctx context.Context, d events.Delivery) error {
	var ev artifactsapi.EvidenceFileEvent
	if err := json.Unmarshal(d.Event.Payload, &ev); err != nil || ev.Repository == "" || ev.Path == "" {
		// A payload the producer committed and this consumer cannot read
		// never becomes readable: failing would park the whole stream.
		r.log().WarnContext(ctx, "evidence file event unreadable; skipped",
			"origin", d.Event.Origin, "seq", d.Event.Seq, "error", err)
		return nil
	}
	return r.Reconcile(ctx, ev.Repository, ev.Path)
}

// Reconcile makes the record of the evidence document at path of
// repository what the file is now, in ctx's transaction. The event that
// led here says only that the file changed, so the same call is right for
// a repeated event, for one that arrives after a later change, and for
// events handled out of order: each leaves the index as the file is.
//
//   - No file: its record, if any, is deleted.
//   - A file that is no document (an attachment): nothing is done.
//   - A document without a verdict, which a federated member sent: see
//     unjudged.
//   - A file whose properties do not parse: logged, nothing is done. An
//     error would be retried for ever and hold every later event back.
//   - A document whose subject is no longer what it names
//     (register.Placed): its record, if any, is deleted.
//   - A revoked record whose file is no longer revoked: a member revoked
//     the evidence and uploaded it again, which judges it again (ruling
//     R6), so the record stays revoked until this member's judge has
//     (Judger).
//   - Otherwise the record is created, left when it is equal, or replaced:
//     the file leads.
func (r Reconciler) Reconcile(ctx context.Context, repository, path string) error {
	if !document(path) {
		return nil
	}
	id := register.ID(repository, path)
	f, err := r.Files.File(ctx, repository, path)
	if errors.Is(err, kernel.ErrNotFound) {
		return r.drop(ctx, id)
	}
	if err != nil {
		return fmt.Errorf("evidence: read %s:%s: %w", repository, path, err)
	}
	if len(f.Properties[facts.Verdict]) == 0 {
		return r.unjudged(ctx, f)
	}
	return r.index(ctx, f)
}

// index makes the record of the judged document f what f says.
func (r Reconciler) index(ctx context.Context, f artifactsapi.EvidenceFile) error {
	repository, path := f.Repository, f.Path
	id := register.ID(repository, path)
	want, err := facts.RecordOf(repository, path, f.SHA256, f.Size, f.Properties)
	if err != nil {
		r.log().WarnContext(ctx, "evidence file is no record; not indexed",
			"repository", repository, "path", path, "error", err)
		return nil
	}
	// From the verdict, which is this member's own, and not from the record
	// property, which a member's change brings along.
	want.Generated = want.Verdict.Reason == evidenceapi.ReasonGenerated
	if !register.Placed(want.Subject) {
		return r.drop(ctx, id)
	}
	want.Subject = register.Scoped(want.Subject)
	want = stored(want)
	records := r.Store.EvidenceRecords()
	// Read first: a create that conflicts would abort a PostgreSQL
	// transaction, and with it the acknowledgement.
	have, err := records.ByID(ctx, id)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
	case err != nil:
		return fmt.Errorf("evidence: record %s: %w", id, err)
	case same(have, want):
		return nil
	case r.Work != nil && reactivated(have, f):
		return r.ask(ctx, repository, path)
	default:
		if err := records.Delete(ctx, id); err != nil {
			return fmt.Errorf("evidence: replace record %s: %w", id, err)
		}
	}
	if err := records.Create(ctx, want); err != nil {
		return fmt.Errorf("evidence: index %s:%s: %w", repository, path, err)
	}
	return nil
}

// drop deletes the record at id; none there is the state wanted.
func (r Reconciler) drop(ctx context.Context, id string) error {
	if _, err := r.Store.EvidenceRecords().ByID(ctx, id); errors.Is(err, kernel.ErrNotFound) {
		return nil
	} else if err != nil {
		return fmt.Errorf("evidence: record %s: %w", id, err)
	}
	if err := r.Store.EvidenceRecords().Delete(ctx, id); err != nil {
		return fmt.Errorf("evidence: delete record %s: %w", id, err)
	}
	return nil
}

// document reports whether path is an evidence document's:
// .evidence/<subject path hash>/<subject digest>/<name>. An attachment
// lies one folder further down and has no record of its own.
func document(path string) bool {
	parts := strings.Split(path, "/")
	return len(parts) == 4 && parts[0] == artifactsapi.EvidenceFolder && parts[3] != ""
}

// stored returns e with its times as the store keeps them, to the
// microsecond, so that a record read back equals the one created.
func stored(e evidenceapi.Evidence) evidenceapi.Evidence {
	e.CreatedAt = e.CreatedAt.UTC().Truncate(time.Microsecond)
	e.RevokedAt = e.RevokedAt.UTC().Truncate(time.Microsecond)
	e.Verdict.DecidedAt = e.Verdict.DecidedAt.UTC().Truncate(time.Microsecond)
	return e
}

// same reports whether two records are equal, their times compared as
// instants at the store's precision and no attachments as none.
func same(a, b evidenceapi.Evidence) bool {
	a, b = stored(a), stored(b)
	if !a.CreatedAt.Equal(b.CreatedAt) || !a.RevokedAt.Equal(b.RevokedAt) ||
		!a.Verdict.DecidedAt.Equal(b.Verdict.DecidedAt) || !slices.Equal(a.Attachments, b.Attachments) {
		return false
	}
	for _, e := range []*evidenceapi.Evidence{&a, &b} {
		e.CreatedAt, e.RevokedAt, e.Verdict.DecidedAt, e.Attachments = time.Time{}, time.Time{}, time.Time{}, nil
	}
	return reflect.DeepEqual(a, b)
}

// reactivated reports whether have, the record of f, is revoked while f no
// longer is, so that the document must be judged again. One the server
// wrote is never judged: its record follows the file.
func reactivated(have evidenceapi.Evidence, f artifactsapi.EvidenceFile) bool {
	return !have.Generated && !have.RevokedAt.IsZero() && len(f.Properties[facts.Revocation]) == 0
}

// unjudged handles a document without a verdict. A member never takes a
// verdict from another (artifactsapi.EvidenceVerdictProperty), so such a
// document is one a member sent, and what it says of itself is that
// member's claim.
//
//   - A file with no record property either is not this server's evidence,
//     a remote repository's cached file for one: nothing is done.
//   - Properties that do not parse: logged, nothing is done.
//   - A subject that is not what the properties name (register.Placed), or
//     whose folder the document is not in: no record.
//   - A claim to be evidence a server wrote itself: no record, and the
//     judge is not asked (ruling R42). Only this server's own Recorder may
//     make a record of that kind, and a judgement is what the kind excludes.
//   - A record this member holds of the same document about the same
//     content: its verdict is written to the file and the record created
//     (ruling R17: the copy of evidence decides nothing again, on whichever
//     member it was made). The held record was made from a statement this
//     member checked, so the new place is tested against that record's type
//     and entity, not only against the sender's claim: an entity's digest
//     is its id's alone, and a second type's folder would fit it as well.
//     A claim that describes the document otherwise than that record does
//     (alike) takes nothing from it: the judge reads the document.
//   - Otherwise the judge is asked (JudgeKind), in this transaction, so
//     the request is made exactly when the event is acknowledged.
//
// A record left from an earlier document at the path is deleted: until the
// new one is judged the path has no record, not another document's.
func (r Reconciler) unjudged(ctx context.Context, f artifactsapi.EvidenceFile) error {
	if len(f.Properties[facts.Record]) == 0 {
		return nil
	}
	repository, path := f.Repository, f.Path
	id := register.ID(repository, path)
	claim, err := facts.ClaimOf(repository, path, f.SHA256, f.Size, f.Properties)
	if err != nil {
		r.log().WarnContext(ctx, "evidence file is no record; not indexed",
			"repository", repository, "path", path, "error", err)
		return nil
	}
	if !register.Placed(claim.Subject) || !filed(claim) {
		return r.drop(ctx, id)
	}
	if claim.Generated {
		r.log().InfoContext(ctx, "evidence another member generated; not indexed", "repository", repository, "path", path)
		return r.dropOther(ctx, id, f.SHA256)
	}
	held, ok, err := r.held(ctx, claim)
	if err != nil {
		return err
	}
	if !ok || !alike(held, claim) {
		if err := r.dropOther(ctx, id, f.SHA256); err != nil {
			return err
		}
		if r.Work == nil {
			return nil
		}
		return r.ask(ctx, repository, path)
	}
	as := claim.Subject
	as.Type, as.EntityType, as.EntityID = held.Subject.Type, held.Subject.EntityType, held.Subject.EntityID
	if !register.Placed(as) {
		r.log().WarnContext(ctx, "evidence file is not where the evidence held of its document is; not indexed",
			"repository", repository, "path", path)
		return r.drop(ctx, id)
	}
	verdict := facts.OfVerdict(held.Verdict)
	if err := r.Files.SetProperties(ctx, repository, path, verdict); err != nil {
		return fmt.Errorf("evidence: record the verdict on %s:%s: %w", repository, path, err)
	}
	f.Properties = maps.Clone(f.Properties)
	maps.Copy(f.Properties, verdict)
	return r.index(ctx, f)
}

// held returns a record of the document claim describes about the content
// it is about, in any repository, revoked or not: the newest one, as the
// zero order gives it. One the server wrote itself is passed over: its
// verdict was never a judgement, so it says nothing of a document someone
// else uploaded.
func (r Reconciler) held(ctx context.Context, claim evidenceapi.Evidence) (evidenceapi.Evidence, bool, error) {
	page := kernel.Page{Limit: kernel.DefaultLimit}
	for {
		found, next, err := r.Store.EvidenceRecords().Search(ctx, evidenceapi.Query{
			SHA256: claim.Subject.SHA256, DocumentSHA256: claim.SHA256, IncludeRevoked: true,
		}, page)
		if err != nil {
			return evidenceapi.Evidence{}, false, fmt.Errorf("evidence: records of document %s: %w", claim.SHA256, err)
		}
		if i := slices.IndexFunc(found, func(e evidenceapi.Evidence) bool { return !e.Generated }); i >= 0 {
			return found[i], true, nil
		}
		if next == "" {
			return evidenceapi.Evidence{}, false, nil
		}
		page.After = next
	}
}

// dropOther deletes the record at id unless it is of the document with
// the digest sha256.
func (r Reconciler) dropOther(ctx context.Context, id, sha256 string) error {
	have, err := r.Store.EvidenceRecords().ByID(ctx, id)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return nil
	case err != nil:
		return fmt.Errorf("evidence: record %s: %w", id, err)
	case have.SHA256 == sha256:
		return nil
	}
	if err := r.Store.EvidenceRecords().Delete(ctx, id); err != nil {
		return fmt.Errorf("evidence: delete record %s: %w", id, err)
	}
	return nil
}

// ask queues the judgement of the document at path of repository. The
// path is the key, so events of one document ask once.
func (r Reconciler) ask(ctx context.Context, repository, path string) error {
	// Two strings always marshal.
	payload, _ := json.Marshal(judgement{Repository: repository, Path: path})
	if err := r.Work.Enqueue(ctx, JudgeKind, register.ID(repository, path), payload); err != nil {
		return fmt.Errorf("evidence: ask for the judgement of %s:%s: %w", repository, path, err)
	}
	return nil
}
