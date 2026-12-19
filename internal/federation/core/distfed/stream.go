package distfed

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/federation/core/port"
	streamsync "github.com/weaveplatform/artifactweave/internal/federation/core/sync"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
)

// Store is what the distribution stream reads and writes, in the
// transaction its context carries.
type Store interface {
	tx.Runner
	Peers() port.PeerStore
	Outbox() outbox.OutboxStore
	Resyncs() port.StreamResyncStore
	DistributionStreams() port.DistributionStreamStore
	Instance() instance.InstanceStore
}

// Stream is the distribution stream kind (decision 0023, "Transfer"): one
// stream per tracker and edge, distribution:<tracker>:<edge>, which carries
// a job's entries from its source to its edge and the edge's status entry
// back on a stream of the same name. Each stream is exchanged with exactly
// one peer, its registration's (model.DistributionJob). What the entries
// mean is releases' (decision 0044): the edge applies them through
// Applier, and the source hands each status entry to Sink.
type Stream struct {
	Store  Store
	Engine *streamsync.Engine
	// Applier stages, completes and aborts the jobs this instance receives
	// as an edge: the releases module's DistributionApplier.
	Applier releasesapi.DistributionApplier
	// Sink records each status entry an edge returns on the source. Without
	// one, a status entry is logged and skipped.
	Sink releasesapi.StatusSink
	// EdgeRole is this instance's own distribution.edge_role: only an edge
	// receives a job's first entry from a source.
	EdgeRole bool
	// Idle is how long an edge's open stream may carry nothing before
	// Retire takes its job as lost (#2136); zero is the engine's
	// retention window, after which the source holds nothing more for it.
	Idle time.Duration
	Log  *slog.Logger
	Now  func() time.Time
}

var (
	_ streamsync.Kind       = Stream{}
	_ streamsync.Recipients = Stream{}
)

func (s Stream) log() *slog.Logger {
	if s.Log == nil {
		return slog.Default()
	}
	return s.Log
}

func (s Stream) now() time.Time {
	if s.Now == nil {
		return time.Now()
	}
	return s.Now()
}

// Name is the stream kind's name.
func (Stream) Name() string { return string(model.StreamDistribution) }

// UseCases is distribution, either way: the source sends the job and
// receives the verdict, and the edge the reverse.
func (Stream) UseCases(streamsync.Direction) []model.UseCase {
	return []model.UseCase{model.UseDistribution}
}

// Streams lists the registered streams: a job's from Open, or from its
// first entry on the edge, until it is forgotten. A finished job's stream
// stays listed until its entries are pruned, which keeps its blobs
// fetchable (Engine.Blob) and its entries within pruning's reach.
func (s Stream) Streams(ctx context.Context) ([]string, error) {
	jobs, err := s.Store.DistributionStreams().List(ctx)
	if err != nil {
		return nil, fmt.Errorf("distribution streams: %w", err)
	}
	out := make([]string, 0, len(jobs))
	for _, j := range jobs {
		out = append(out, j.Stream)
	}
	return out, nil
}

// job is stream's registration; ok is false when it has none.
func (s Stream) job(ctx context.Context, stream string) (model.DistributionJob, bool, error) {
	j, err := s.Store.DistributionStreams().Get(ctx, stream)
	return registration(stream, j, err)
}

func (s Stream) lockJob(ctx context.Context, stream string) (model.DistributionJob, bool, error) {
	j, err := s.Store.DistributionStreams().Lock(ctx, stream)
	return registration(stream, j, err)
}

func registration(stream string, j model.DistributionJob, err error) (model.DistributionJob, bool, error) {
	if errors.Is(err, kernel.ErrNotFound) {
		return model.DistributionJob{}, false, nil
	}
	if err != nil {
		return model.DistributionJob{}, false, fmt.Errorf("distribution stream %s: %w", stream, err)
	}
	return j, true, nil
}

// edgeOf is the edge a distribution stream's name names.
func edgeOf(stream string) (string, bool) {
	kind, rest, err := model.ParseStream(stream)
	if err != nil || kind != model.StreamDistribution {
		return "", false
	}
	tracker, edge, ok := strings.Cut(rest, ":")
	if !ok || tracker == "" || edge == "" {
		return "", false
	}
	return edge, true
}

// awaits reports whether this instance, an edge, takes a source's first
// entry on stream: a stream not registered here whose name names this
// instance as its edge.
func (s Stream) awaits(ctx context.Context, stream string) (bool, error) {
	if !s.EdgeRole {
		return false, nil
	}
	edge, ok := edgeOf(stream)
	if !ok {
		return false, nil
	}
	self, err := s.Engine.Self(ctx)
	if err != nil {
		return false, err //nolint:wrapcheck // the engine names what it read
	}
	return edge == self, nil
}

// Subscribers is the stream's one peer. An edge does not know a job's
// stream before its first entry, so for a stream that names it as edge
// every distribution peer may be the source; AllowsStream admits the one
// that sends first, and Apply registers it.
func (s Stream) Subscribers(ctx context.Context, stream string) ([]string, error) {
	j, ok, err := s.job(ctx, stream)
	if err != nil || ok {
		return peerOf(j, ok), err
	}
	if awaited, err := s.awaits(ctx, stream); err != nil || !awaited {
		return nil, err
	}
	peers, err := s.Store.Peers().List(ctx, port.PeerFilter{UseCase: model.UseDistribution})
	if err != nil {
		return nil, fmt.Errorf("distribution peers: %w", err)
	}
	out := make([]string, 0, len(peers))
	for _, p := range peers {
		out = append(out, p.InstanceID)
	}
	return out, nil
}

func peerOf(j model.DistributionJob, ok bool) []string {
	if !ok {
		return nil
	}
	return []string{j.Peer}
}

// Recipients is the registered stream's one peer: an edge sends nothing on
// a stream before a source's entry has registered it.
func (s Stream) Recipients(ctx context.Context, stream string) ([]string, error) {
	j, ok, err := s.job(ctx, stream)
	return peerOf(j, ok), err
}

// AllowsStream admits only the stream's own peer: on the source its edge,
// which must still report the edge role to be sent anything, and on the
// edge its source. An edge admits a stream not registered yet from any
// distribution peer, as its first entry, but only one registers it. A
// source receives nothing more on a stream it found diverged (receivesFrom).
func (s Stream) AllowsStream(ctx context.Context, stream string, p model.Peer, d streamsync.Direction) (bool, error) {
	j, ok, err := s.job(ctx, stream)
	switch {
	case err != nil:
		return false, err
	case !ok:
		if d != streamsync.Receive {
			return false, nil
		}
		return s.awaits(ctx, stream)
	case p.InstanceID != j.Peer:
		return false, nil
	case j.Role == model.DistributionSource && d == streamsync.Send:
		return p.EdgeRole, nil
	case j.Role == model.DistributionSource:
		return s.receivesFrom(ctx, j)
	}
	return true, nil
}

// receivesFrom refuses the edge's entries once the source's own cursor to
// it is marked diverged (REC-04, #2580). The edge's status entries are a
// separate direction the engine still finds healthy: a restored source
// merely lags on them, so a full sync or the edge's re-push would hand the
// abort the backup lacks to the job it holds open, depending only on
// whether the edge's check got through before the restore. The diverged
// stream carries nothing more (decision 0023); the refusal lets the edge
// forget it (PushRefused), and the job ends as lost or by maintenance.
func (s Stream) receivesFrom(ctx context.Context, j model.DistributionJob) (bool, error) {
	c, err := s.Store.Outbox().Cursor(ctx, j.Peer, j.Stream)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return true, nil
	case err != nil:
		return false, fmt.Errorf("peer %s cursor on %s: %w", j.Peer, j.Stream, err)
	}
	return c.DivergedAt.IsZero(), nil
}

// References reports whether one of this instance's entries on stream,
// which the engine keeps until the peer acknowledged them and they are
// pruned, carries the blob: an artifact entry's content. On the source
// an open job's content stays referenced after its entry is pruned, as
// releases' DistributionContent tells: the edge acknowledges an entry
// whose content it failed to fetch and fetches it again later, which
// pruning alone would refuse for ever (#2164).
func (s Stream) References(ctx context.Context, stream, sha256 string) (bool, error) {
	self, err := s.Engine.Self(ctx)
	if err != nil {
		return false, err //nolint:wrapcheck // the engine names what it read
	}
	var after int64
	for {
		entries, err := s.Store.Outbox().Read(ctx, self, stream, after, streamsync.MaxBatch)
		if err != nil {
			return false, fmt.Errorf("read %s after %d: %w", stream, after, err)
		}
		for _, en := range entries {
			if en.BlobSHA256 == sha256 {
				return true, nil
			}
			after = en.Seq
		}
		if len(entries) < streamsync.MaxBatch {
			return s.carries(ctx, stream, sha256)
		}
	}
}

// carries asks releases whether the source's open job on stream still
// needs the content sha256. A closed job, cancelled or finished, carries
// nothing, so a withdrawn entry's content is not served again (#2144).
func (s Stream) carries(ctx context.Context, stream, sha256 string) (bool, error) {
	content, ok := s.Sink.(releasesapi.DistributionContent)
	if !ok {
		return false, nil
	}
	j, ok, err := s.job(ctx, stream)
	if err != nil || !ok || j.Role != model.DistributionSource || j.State != model.DistributionOpen {
		return false, err
	}
	carried, err := content.Carries(ctx, stream, sha256)
	if err != nil {
		return false, fmt.Errorf("content of %s: %w", stream, err)
	}
	return carried, nil
}

// Apply applies the peer's entry. On the edge a job's first entry
// registers its stream with the source as its peer, and every entry but a
// withheld one goes to the Applier, which also appends the job's status entry once it has
// one (DistributionTransport.Append). On the source the edge's status entry
// goes to the Sink, inside this transaction, so the engine's applied
// position makes the hand-over exactly once.
func (s Stream) Apply(ctx context.Context, en outbox.OutboxEntry, held bool) error {
	j, ok, err := s.job(ctx, en.Stream)
	if err != nil {
		return err
	}
	if !ok {
		now := s.now()
		j = model.DistributionJob{
			Stream: en.Stream, Peer: en.Origin, Role: model.DistributionEdge,
			State: model.DistributionOpen, Created: now, Touched: now,
		}
		if err := s.Store.DistributionStreams().Register(ctx, j); err != nil {
			return fmt.Errorf("register distribution stream %s: %w", en.Stream, err)
		}
	} else if j.Role == model.DistributionEdge {
		if err := s.touch(ctx, en.Stream); err != nil {
			return err
		}
	}
	if j.Role == model.DistributionSource {
		return s.received(ctx, en)
	}
	if en.EventType == outbox.EventWithheld {
		// An entry the source withdrew when it cancelled the job (Cancel):
		// it moves the position on and carries nothing to stage.
		return nil
	}
	if err := s.Applier.Apply(ctx, en.Origin, en.Stream, entryOf(en), held); err != nil {
		return fmt.Errorf("apply %s %d: %w", en.Stream, en.Seq, err)
	}
	return nil
}

// received hands an edge's status entry to the Sink. A status entry that
// cannot be read is skipped, as an entry type this instance does not know
// is, rather than stopping the stream: the edge sends one per job, so a
// retry would read it no better.
func (s Stream) received(ctx context.Context, en outbox.OutboxEntry) error {
	if en.EventType != releasesapi.EntryStatus {
		return nil
	}
	var st releasesapi.StatusEntry
	if err := releasesapi.Decode(entryOf(en), &st); err != nil {
		s.log().WarnContext(ctx, "distribution status entry skipped: unreadable",
			"edge", en.Origin, "stream", en.Stream, "seq", en.Seq, "error", err)
		return nil
	}
	if s.Sink == nil {
		s.log().WarnContext(ctx, "distribution status entry skipped: no status sink",
			"edge", en.Origin, "stream", en.Stream, "status", st.Status)
		return nil
	}
	if err := s.Sink.Received(ctx, en.Origin, en.Stream, st); err != nil {
		return fmt.Errorf("record the status of %s from %s: %w", en.Stream, en.Origin, err)
	}
	return nil
}

// entryOf is en as releases reads it.
func entryOf(en outbox.OutboxEntry) releasesapi.Entry {
	return releasesapi.Entry{Type: en.EventType, Payload: en.Payload, BlobSHA256: en.BlobSHA256, BlobSize: en.BlobSize}
}

// Publish makes the edge's staged artifacts waiting for the blob held, and
// touches the stream: content arriving is the job moving on.
func (s Stream) Publish(ctx context.Context, stream, sha256 string, size int64) error {
	if err := s.Applier.Publish(ctx, stream, sha256, size); err != nil {
		return err //nolint:wrapcheck // the applier names the stream
	}
	return s.touch(ctx, stream)
}

// Pending lists the sizes the edge's staged artifacts waiting for the blob
// declare.
func (s Stream) Pending(ctx context.Context, stream, sha256 string) ([]int64, error) {
	return s.Applier.Pending(ctx, stream, sha256) //nolint:wrapcheck // the applier names the stream
}

// Priority is the delivery engine's dispatch order for a distribution
// stream (streamsync.Engine.Priority): the job's priority as Open recorded
// it, from releasesapi.PriorityLow to PriorityHigh, so a higher job's
// dispatch is queued an hour further ahead per level (PriorityLead). A
// stream that is not registered, an edge's included, ranks lowest.
func Priority(st Store) func(ctx context.Context, stream string) int {
	return func(ctx context.Context, stream string) int {
		j, err := st.DistributionStreams().Get(ctx, stream)
		if err != nil {
			return releasesapi.PriorityLow
		}
		return min(max(j.Priority, releasesapi.PriorityLow), releasesapi.PriorityHigh)
	}
}
