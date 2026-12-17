package distfed

import (
	"context"
	"errors"
	"fmt"

	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
)

// Transport is releases/api's DistributionTransport over the distribution
// stream kind and its engine: the source opens, fills, cancels and closes
// its jobs' streams through it, and an edge appends its status entries.
type Transport struct{ Stream Stream }

var _ releasesapi.DistributionTransport = Transport{}

// Open registers tracker's stream for edge with priority, in the caller's
// transaction. Nothing is queued until its first entry: Append starts the
// edge's dispatcher, queued ahead by the job's priority (Priority), and
// until it sends, Progress reads 0 and 0, the job in queue.
func (t Transport) Open(ctx context.Context, tracker int64, edge string, priority int) (string, error) {
	s := t.Stream
	stream := model.DistributionStream(tracker, edge)
	err := s.Store.Tx(ctx, func(ctx context.Context) error {
		p, err := s.Store.Peers().Get(ctx, edge)
		if errors.Is(err, kernel.ErrNotFound) {
			return fmt.Errorf("edge %s: %w", edge, kernel.ErrNotFound)
		} else if err != nil {
			return fmt.Errorf("read peer %s: %w", edge, err)
		}
		if !p.Has(model.UseDistribution) || !p.EdgeRole {
			return fmt.Errorf("peer %s is not a distribution edge: %w", edge, kernel.ErrInvalid)
		}
		self, err := s.Engine.Self(ctx)
		if err != nil {
			return err //nolint:wrapcheck // the engine names what it read
		}
		// The outbox keeps a stream's numbering for ever: a stream used
		// before would start the edge past sequence 1, which it refuses.
		if head, err := s.Store.Outbox().LastSeq(ctx, self, stream); err != nil {
			return fmt.Errorf("stream %s head: %w", stream, err)
		} else if head > 0 {
			return fmt.Errorf("distribution stream %s was used before: %w", stream, kernel.ErrConflict)
		}
		if err := s.Store.DistributionStreams().Register(ctx, model.DistributionJob{
			Stream: stream, Peer: edge, Role: model.DistributionSource, Priority: priority,
			State: model.DistributionOpen, Created: s.now(),
		}); err != nil {
			return fmt.Errorf("register distribution stream %s: %w", stream, err)
		}
		return nil
	})
	if err != nil {
		return "", err //nolint:wrapcheck // the callback names its failures
	}
	return stream, nil
}

// Append adds e to stream in the caller's transaction (Engine.Append).
func (t Transport) Append(ctx context.Context, stream string, e releasesapi.Entry) error {
	j, ok, err := t.Stream.job(ctx, stream)
	switch {
	case err != nil:
		return err
	case !ok:
		return fmt.Errorf("distribution stream %s: %w", stream, kernel.ErrNotFound)
	case j.State != model.DistributionOpen:
		return fmt.Errorf("distribution stream %s is closed: %w", stream, kernel.ErrConflict)
	}
	if j.Role == model.DistributionEdge {
		// The edge's status entry: its stream gets the idle bound again
		// for the source to answer it (Retire).
		if err := t.Stream.touch(ctx, stream); err != nil {
			return err
		}
	}
	if _, err := t.Stream.Engine.Append(ctx, outbox.OutboxEntry{
		Stream: stream, EventType: e.Type, Payload: e.Payload, BlobSHA256: e.BlobSHA256, BlobSize: e.BlobSize,
	}); err != nil {
		return err //nolint:wrapcheck // the engine names the stream
	}
	return nil
}

// Wake starts stream's delivery now (Engine.Wake).
func (t Transport) Wake(ctx context.Context, stream string) error {
	return t.Stream.Engine.Wake(ctx, stream) //nolint:wrapcheck // the engine names the stream
}

// Cancel withdraws the entries the edge has not acknowledged, appends an
// abort entry, wakes the stream and closes it, in one transaction. Each
// withdrawn entry keeps its place as a withheld entry
// (outbox.OutboxStore.Withhold), so the edge's position moves past it
// without a gap and it carries nothing: an edge that had not started the
// job applies nothing but the abort and places nothing, and an edge that
// had started it discards its staging. An entry sent and applied before
// its acknowledgement came back was received regardless; the abort that
// follows discards it.
func (t Transport) Cancel(ctx context.Context, stream string) error {
	s := t.Stream
	return s.Store.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // the callback names its failures
		j, ok, err := s.lockJob(ctx, stream)
		switch {
		case err != nil:
			return err
		case !ok:
			return fmt.Errorf("distribution stream %s: %w", stream, kernel.ErrNotFound)
		case j.Role != model.DistributionSource:
			return fmt.Errorf("distribution stream %s is an edge's: %w", stream, kernel.ErrInvalid)
		case j.State != model.DistributionOpen:
			return nil
		}
		if err := t.withdraw(ctx, j); err != nil {
			return err
		}
		abort, err := releasesapi.NewEntry(releasesapi.EntryAbort, releasesapi.AbortEntry{V: releasesapi.PayloadVersion})
		if err != nil {
			return err //nolint:wrapcheck // NewEntry names the entry
		}
		if err := t.Append(ctx, stream, abort); err != nil {
			return err
		}
		// A normal Close needs no further reply. Record the cancellation
		// so Retire can still await the edge after pruning the abort.
		if err := s.touch(ctx, stream); err != nil {
			return err
		}
		if err := t.Wake(ctx, stream); err != nil {
			return err
		}
		return t.Close(ctx, stream)
	})
}

// withdraw withholds j's entries past the edge's acknowledged position.
func (t Transport) withdraw(ctx context.Context, j model.DistributionJob) error {
	s := t.Stream
	self, err := s.Engine.Self(ctx)
	if err != nil {
		return err //nolint:wrapcheck // the engine names what it read
	}
	c, err := s.Store.Outbox().Cursor(ctx, j.Peer, j.Stream)
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		return fmt.Errorf("peer %s cursor on %s: %w", j.Peer, j.Stream, err)
	}
	if _, err := s.Store.Outbox().Withhold(ctx, self, j.Stream, c.AckedSeq); err != nil {
		return fmt.Errorf("withdraw %s after %d: %w", j.Stream, c.AckedSeq, err)
	}
	return nil
}

// Progress reads the stream's peer cursor: the highest sequence sent and
// the highest acknowledged, which number the entries from 1.
func (t Transport) Progress(ctx context.Context, stream string) (sent, acked int64, err error) {
	j, ok, err := t.Stream.job(ctx, stream)
	if err != nil {
		return 0, 0, err
	}
	if !ok {
		return 0, 0, fmt.Errorf("distribution stream %s: %w", stream, kernel.ErrNotFound)
	}
	c, err := t.Stream.Store.Outbox().Cursor(ctx, j.Peer, stream)
	if errors.Is(err, kernel.ErrNotFound) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, fmt.Errorf("peer %s cursor on %s: %w", j.Peer, stream, err)
	}
	// The cursor's sent position can trail its acknowledged one
	// (outbox.PeerCursor); nothing acknowledged was unsent.
	return max(c.SentSeq, c.AckedSeq), c.AckedSeq, nil
}

// Close marks stream closed.
func (t Transport) Close(ctx context.Context, stream string) error {
	if err := t.Stream.Store.DistributionStreams().Close(ctx, stream); err != nil {
		return fmt.Errorf("close distribution stream %s: %w", stream, err)
	}
	return nil
}

// Diverged reports whether the source's stream has diverged from its edge:
// the sync engine marked the edge's cursor on it, or this instance's
// applied position on the edge's status entries (REC-04). An edge's stream
// and one not registered here read false.
func (t Transport) Diverged(ctx context.Context, stream string) (bool, error) {
	s := t.Stream
	j, ok, err := s.job(ctx, stream)
	if err != nil || !ok || j.Role != model.DistributionSource {
		return false, err
	}
	c, err := s.Store.Outbox().Cursor(ctx, j.Peer, stream)
	switch {
	case err == nil && !c.DivergedAt.IsZero():
		return true, nil
	case err != nil && !errors.Is(err, kernel.ErrNotFound):
		return false, fmt.Errorf("peer %s cursor on %s: %w", j.Peer, stream, err)
	}
	m, err := s.Store.Outbox().Applied(ctx, j.Peer, stream)
	if err != nil {
		return false, fmt.Errorf("status position on %s: %w", stream, err)
	}
	return !m.DivergedAt.IsZero(), nil
}

// Abandon forgets the source's stream now (forget), in one transaction:
// its entries, numbering, cursor with the divergence mark and pending
// notice, applied position, failed fetches and registration. Unlike Cancel
// it appends no abort, which a diverged stream would never deliver. A late
// status from the edge then finds no stream here and the edge forgets its
// own (PushRefused).
func (t Transport) Abandon(ctx context.Context, stream string) error {
	s := t.Stream
	return s.Store.Tx(ctx, func(ctx context.Context) error { //nolint:wrapcheck // the callback names its failures
		j, ok, err := s.lockJob(ctx, stream)
		switch {
		case err != nil:
			return err
		case !ok:
			return fmt.Errorf("distribution stream %s: %w", stream, kernel.ErrNotFound)
		case j.Role != model.DistributionSource:
			return fmt.Errorf("distribution stream %s is an edge's: %w", stream, kernel.ErrInvalid)
		}
		s.log().WarnContext(ctx, "distribution stream abandoned: its records are forgotten", "stream", stream, "edge", j.Peer)
		return s.forget(ctx, j)
	})
}
