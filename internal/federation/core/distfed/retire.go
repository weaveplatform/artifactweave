package distfed

import (
	"context"
	"errors"
	"fmt"

	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
)

// RetireKind runs as often as the engine prunes (Retire). The kind string
// is persisted in work items, so it never changes.
const RetireKind = "federation.distribution-retire"

// GeneralLost is the general error of a job whose stream can no longer
// reach its edge [I]: entries the edge never acknowledged were pruned at
// the retention window, which flags the edge for a full sync that a
// distribution stream cannot take, or the edge is no longer a distribution
// peer. No published 7.x text covers it.
const GeneralLost = "Distribution stream lost"

// Retire ends the distribution streams that are done, each in its own
// transaction, and goes on past one that fails (RetireKind):
//
//   - The edge closes its stream once the source acknowledged its status
//     entry.
//   - A closed stream whose entries are all pruned, which needs the peer to
//     have acknowledged them, is forgotten on both sides: the peer's cursor
//     and the full-sync flags go (Engine.Forget) with every outbox record
//     of the stream (its numbering, the applied positions and the failed
//     blob fetches) and its registration, and on the edge the job's
//     receipt (DistributionApplier.Discard).
//   - A source's open stream whose edge was flagged for a full sync, or
//     that is no longer a distribution peer, fails its job with GeneralLost
//     through the Sink and is forgotten with its remaining entries, so it
//     is neither retried nor reported again. An edge forgets the stream of
//     a source that is no longer a distribution peer.
func (s Stream) Retire(ctx context.Context) error {
	jobs, err := s.Store.DistributionStreams().List(ctx)
	if err != nil {
		return fmt.Errorf("distribution streams: %w", err)
	}
	var errs []error
	for _, j := range jobs {
		if err := s.Store.Tx(ctx, func(ctx context.Context) error { return s.retire(ctx, j.Stream) }); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (s Stream) retire(ctx context.Context, stream string) error {
	j, ok, err := s.job(ctx, stream)
	if err != nil || !ok {
		return err
	}
	self, err := s.Engine.Self(ctx)
	if err != nil {
		return err //nolint:wrapcheck // the engine names what it read
	}
	p, err := s.Store.Peers().Get(ctx, j.Peer)
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		return fmt.Errorf("read peer %s: %w", j.Peer, err)
	}
	gone := err != nil || !p.Has(model.UseDistribution)
	switch j.Role {
	case model.DistributionSource:
		_, err := s.Store.Resyncs().Get(ctx, self, j.Peer, stream)
		if err != nil && !errors.Is(err, kernel.ErrNotFound) {
			return fmt.Errorf("full-sync flag of %s on %s: %w", j.Peer, stream, err)
		}
		if err == nil || gone {
			return s.lose(ctx, j)
		}
	case model.DistributionEdge:
		if gone {
			return s.forget(ctx, j)
		}
		if j.State == model.DistributionOpen {
			closed, err := s.answered(ctx, self, j)
			if err != nil || !closed {
				return err
			}
			j.State = model.DistributionClosed
		}
	}
	if j.State != model.DistributionClosed {
		return nil
	}
	held, err := s.Store.Outbox().Read(ctx, self, stream, 0, 1)
	if err != nil {
		return fmt.Errorf("read %s: %w", stream, err)
	}
	if len(held) > 0 {
		return nil
	}
	return s.forget(ctx, j)
}

// answered closes the edge's stream once the source acknowledged every
// entry the edge appended, its status entry among them.
func (s Stream) answered(ctx context.Context, self string, j model.DistributionJob) (bool, error) {
	head, err := s.Store.Outbox().LastSeq(ctx, self, j.Stream)
	if err != nil {
		return false, fmt.Errorf("stream %s head: %w", j.Stream, err)
	}
	if head == 0 {
		return false, nil
	}
	c, err := s.Store.Outbox().Cursor(ctx, j.Peer, j.Stream)
	if errors.Is(err, kernel.ErrNotFound) || (err == nil && c.AckedSeq < head) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("peer %s cursor on %s: %w", j.Peer, j.Stream, err)
	}
	if err := s.Store.DistributionStreams().Close(ctx, j.Stream); err != nil {
		return false, fmt.Errorf("close distribution stream %s: %w", j.Stream, err)
	}
	return true, nil
}

// lose fails the source's open job with GeneralLost and forgets its stream
// with the entries it still holds (forget). A closed job's outcome is the source's
// already, so it is forgotten without one.
func (s Stream) lose(ctx context.Context, j model.DistributionJob) error {
	if j.State == model.DistributionOpen {
		s.log().WarnContext(ctx, "distribution stream lost: its job fails", "stream", j.Stream, "edge", j.Peer)
		if s.Sink != nil {
			if err := s.Sink.Received(ctx, j.Peer, j.Stream, releasesapi.StatusEntry{
				V: releasesapi.PayloadVersion, Status: releasesapi.StatusFailed, GeneralError: GeneralLost,
			}); err != nil {
				return fmt.Errorf("record the loss of %s: %w", j.Stream, err)
			}
		}
	}
	return s.forget(ctx, j)
}

// forget ends this instance's exchange of the stream. Beyond the engine's
// cursor and full-sync flags, every record the outbox keeps of the stream
// goes (outbox.OutboxStore.DeleteStream): the entries still held, the
// stream's numbering on both origins, the applied positions and the
// failed fetches. Kept, they would add rows with every job for as long as
// the instance runs (#2137). Tracker ids are drawn at random, so a
// forgotten stream's name does not come back. An entry the source sends
// again after the edge forgot the stream, its acknowledgement lost for
// longer than the edge took to close and prune the stream, starts the job
// afresh there; the edge completes a version it holds with the same
// manifest again without change.
func (s Stream) forget(ctx context.Context, j model.DistributionJob) error {
	if err := s.Engine.Forget(ctx, j.Peer, j.Stream); err != nil {
		return err //nolint:wrapcheck // the engine names the stream
	}
	if err := s.Store.Outbox().DeleteStream(ctx, j.Stream); err != nil {
		return fmt.Errorf("delete the records of %s: %w", j.Stream, err)
	}
	if j.Role == model.DistributionEdge && s.Applier != nil {
		if err := s.Applier.Discard(ctx, j.Peer, j.Stream); err != nil {
			return fmt.Errorf("discard the job of %s: %w", j.Stream, err)
		}
	}
	if err := s.Store.DistributionStreams().Delete(ctx, j.Stream); err != nil {
		return fmt.Errorf("forget distribution stream %s: %w", j.Stream, err)
	}
	return nil
}
