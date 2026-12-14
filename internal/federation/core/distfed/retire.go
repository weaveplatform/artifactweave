package distfed

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	streamsync "github.com/weaveplatform/artifactweave/internal/federation/core/sync"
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
// peer. An edge whose stream stays idle reports the same text
// (DistributionApplier.Expire). No published 7.x text covers it.
const GeneralLost = releasesapi.GeneralLost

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
//     receipt (DistributionApplier.Discard). A cancelled source also waits
//     for the edge's reply or the same lost-status window as an open job.
//   - A source's open stream whose edge was flagged for a full sync, or
//     that is no longer a distribution peer, fails its job with GeneralLost
//     through the Sink and is forgotten with its remaining entries, so it
//     is neither retried nor reported again. So is one the edge
//     acknowledged whole without its status arriving for twice the idle
//     bound (silent). An edge forgets the stream of a source that is no
//     longer a distribution peer.
//   - An edge's open stream that has carried nothing either way for the
//     idle bound (Idle, the outbox retention window by default) is one its
//     source has lost: anything the source still held for the edge expired
//     at that window. An unfinished job fails with GeneralLost
//     (DistributionApplier.Expire), which releases what it staged and
//     appends its status entry for a source that still waits; a stream
//     whose status entry then stays unanswered for the bound is forgotten
//     (#2136).
//   - A job the Applier still has staged or holds a receipt of, whose
//     stream this instance no longer registers for that source, is
//     discarded, so nothing it staged outlives its stream (#2136).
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
	errs = append(errs, s.sweep(ctx))
	return errors.Join(errs...)
}

// PushRefused ends an edge's status exchange when its source no longer
// accepts that stream. The refusal concerns this job alone, so the peer
// remains available for its other streams.
func (s Stream) PushRefused(ctx context.Context, peer, stream string) (bool, error) {
	var handled bool
	err := s.Store.Tx(ctx, func(ctx context.Context) error {
		j, ok, err := s.lockJob(ctx, stream)
		if err != nil {
			return err
		}
		if !ok {
			handled = true // Retirement already removed the stream during the push.
			return nil
		}
		if j.Peer != peer || j.Role != model.DistributionEdge {
			return nil
		}
		if j.State != model.DistributionClosed {
			if s.Applier == nil {
				return nil
			}
			_, done, err := s.Applier.Outcome(ctx, j.Peer, j.Stream)
			if err != nil {
				return fmt.Errorf("read outcome for %s: %w", stream, err)
			}
			if !done {
				return nil
			}
		}
		handled = true
		return s.forget(ctx, j)
	})
	if err != nil {
		return false, fmt.Errorf("retire refused distribution stream %s: %w", stream, err)
	}
	return handled, nil
}

// sweep discards each job the Applier keeps whose stream is not
// registered here with its source as peer, each in its own transaction.
// The first entry registers a stream in the transaction that stages it
// and forget discards in the one that deletes it, so such a job is one
// whose stream went some other way.
func (s Stream) sweep(ctx context.Context) error {
	if s.Applier == nil {
		return nil
	}
	jobs, err := s.Applier.Jobs(ctx)
	if err != nil {
		return fmt.Errorf("received distribution jobs: %w", err)
	}
	var errs []error
	for _, rj := range jobs {
		err := s.Store.Tx(ctx, func(ctx context.Context) error {
			j, ok, err := s.job(ctx, rj.Stream)
			if err != nil || (ok && j.Peer == rj.Origin) {
				return err
			}
			s.log().WarnContext(ctx, "distribution job without its stream: discarded",
				"stream", rj.Stream, "source", rj.Origin)
			if err := s.Applier.Discard(ctx, rj.Origin, rj.Stream); err != nil {
				return fmt.Errorf("discard the job of %s: %w", rj.Stream, err)
			}
			return nil
		})
		if err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// idle is how long an edge's open stream may carry nothing before its job
// is taken as lost: Idle, else the engine's retention window.
func (s Stream) idle() time.Duration {
	switch {
	case s.Idle > 0:
		return s.Idle
	case s.Engine != nil && s.Engine.Retention > 0:
		return s.Engine.Retention
	}
	return streamsync.DefaultRetention
}

// expire ends the edge's open stream j once it has carried nothing for the
// idle bound: an unfinished job fails (DistributionApplier.Expire) and the
// stream is touched, so its status entry gets the bound again to be
// answered; a finished job's stream, its status unanswered, is forgotten.
func (s Stream) expire(ctx context.Context, j model.DistributionJob) error {
	last := j.Touched
	if last.IsZero() {
		last = j.Created
	}
	if s.now().Sub(last) < s.idle() || s.Applier == nil {
		return nil
	}
	_, done, err := s.Applier.Outcome(ctx, j.Peer, j.Stream)
	if err != nil {
		return fmt.Errorf("outcome of %s: %w", j.Stream, err)
	}
	if done {
		s.log().WarnContext(ctx, "distribution status unanswered past the idle bound: the stream is forgotten",
			"stream", j.Stream, "source", j.Peer)
		return s.forget(ctx, j)
	}
	if err := s.Applier.Expire(ctx, j.Peer, j.Stream); err != nil {
		return fmt.Errorf("expire the job of %s: %w", j.Stream, err)
	}
	return s.touch(ctx, j.Stream)
}

// silent reports whether the source's job j has had every entry
// acknowledged and then heard nothing for twice the idle bound. An edge
// reports within one bound of its last progress, its own expiry
// included, and keeps that status for one more before it forgets the
// stream; a job still silent after both had its status lost (#2164).
// The last push stands in for the last acknowledgement, which the cursor
// does not date.
func (s Stream) silent(ctx context.Context, self string, j model.DistributionJob) (bool, error) {
	head, err := s.Store.Outbox().LastSeq(ctx, self, j.Stream)
	if err != nil {
		return false, fmt.Errorf("stream %s head: %w", j.Stream, err)
	}
	if head == 0 {
		return false, nil
	}
	c, err := s.Store.Outbox().Cursor(ctx, j.Peer, j.Stream)
	if errors.Is(err, kernel.ErrNotFound) {
		return false, nil
	} else if err != nil {
		return false, fmt.Errorf("peer %s cursor on %s: %w", j.Peer, j.Stream, err)
	}
	if c.AckedSeq < head {
		return false, nil
	}
	last := j.Created
	for _, t := range []time.Time{j.Touched, c.LastSent} {
		if t.After(last) {
			last = t
		}
	}
	if s.now().Sub(last) < 2*s.idle() {
		return false, nil
	}
	s.log().WarnContext(ctx, "distribution job acknowledged but never reported: its status was lost",
		"stream", j.Stream, "edge", j.Peer)
	return true, nil
}

// touch records that stream carried something now (model.DistributionJob's
// Touched).
func (s Stream) touch(ctx context.Context, stream string) error {
	if err := s.Store.DistributionStreams().Touch(ctx, stream, s.now()); err != nil {
		return fmt.Errorf("touch distribution stream %s: %w", stream, err)
	}
	return nil
}

func (s Stream) retire(ctx context.Context, stream string) error {
	j, ok, err := s.lockJob(ctx, stream)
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
		if j.State == model.DistributionOpen {
			silent, err := s.silent(ctx, self, j)
			if err != nil {
				return err
			}
			if silent {
				return s.lose(ctx, j)
			}
		}
	case model.DistributionEdge:
		if gone {
			return s.forget(ctx, j)
		}
		if j.State == model.DistributionOpen {
			closed, err := s.answered(ctx, self, j)
			if err != nil {
				return err
			}
			if !closed {
				return s.expire(ctx, j)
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
	if j.Role == model.DistributionSource && !j.Touched.IsZero() {
		// The edge sends only its status. Its applied position commits
		// with the sink call, independently of the abort acknowledgement.
		m, err := s.Store.Outbox().Applied(ctx, j.Peer, stream)
		if err != nil {
			return fmt.Errorf("status position on %s: %w", stream, err)
		}
		if m.LastSeq == 0 {
			lost, err := s.silent(ctx, self, j)
			if err != nil || !lost {
				return err
			}
		}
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

// LockDelivery serialises the engine's local work with retirement. Closed
// jobs still send until pruned. A first incoming entry can register a new
// job, subject to the usual grant check in the apply transaction.
func (s Stream) LockDelivery(ctx context.Context, peer, stream string, d streamsync.Direction) error {
	j, ok, err := s.lockJob(ctx, stream)
	if err != nil {
		return err
	}
	if !ok && d == streamsync.Receive {
		return nil
	}
	if !ok || j.Peer != peer {
		return streamsync.ErrNoStream
	}
	return nil
}
