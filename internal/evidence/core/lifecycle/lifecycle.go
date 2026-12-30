package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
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

// Files reads an evidence file's present state: artifactsapi.EvidenceFiles.File.
type Files interface {
	File(ctx context.Context, repository, path string) (artifactsapi.EvidenceFile, error)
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
//   - A file that is no document (an attachment), and one without a
//     verdict, which only a federated member's can lack: nothing is done.
//   - A file whose properties do not parse: logged, nothing is done. An
//     error would be retried for ever and hold every later event back.
//   - A document whose subject is no longer what it names
//     (register.Placed): its record, if any, is deleted.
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
		return nil
	}
	want, err := facts.RecordOf(repository, path, f.SHA256, f.Size, f.Properties)
	if err != nil {
		r.log().WarnContext(ctx, "evidence file is no record; not indexed",
			"repository", repository, "path", path, "error", err)
		return nil
	}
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
