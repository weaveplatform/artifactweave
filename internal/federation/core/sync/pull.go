package sync

import (
	"context"
	"errors"
	"fmt"

	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
)

// Events serves a peer that pulls (the peer API's GET
// streams/{stream}/events): up to limit of this instance's entries on
// stream after the caller's verified position. ErrGone starts a snapshot
// for a pruned gap or authorized reset. A foreign position records and
// returns divergence, except the position a completed recovery replaced:
// that one is answered ErrGone and left to the snapshot request to judge.
// A successful pull acknowledges the caller's position.
func (e *Engine) Events(ctx context.Context, caller model.Peer, stream string, at outbox.StreamPosition, limit int) (Page, error) {
	k, err := e.authorize(ctx, caller, stream, Send)
	if err != nil {
		return Page{}, err
	}
	if limit < 1 || limit > MaxBatch {
		return Page{}, fmt.Errorf("limit must be 1 to %d: %w", MaxBatch, kernel.ErrInvalid)
	}
	self, err := e.self(ctx)
	if err != nil {
		return Page{}, err
	}
	if at.Seq < 0 {
		return Page{}, fmt.Errorf("after must be non-negative: %w", kernel.ErrInvalid)
	}
	var page Page
	var refusal error
	err = e.Store.Tx(ctx, func(ctx context.Context) error {
		if err := lockDelivery(ctx, k, caller.InstanceID, stream, Send); err != nil {
			return err
		}
		v, err := e.verify(ctx, self, caller.InstanceID, stream, at)
		if err != nil {
			return err
		}
		c, err := e.cursor(ctx, caller.InstanceID, stream)
		if err != nil {
			return err
		}
		authorized, err := e.requestCurrent(ctx, c)
		if err != nil {
			return err
		}
		adopted, err := e.acceptReceipt(ctx, c, at, authorized, v)
		if err != nil {
			return err
		}
		if !adopted && (v == foreign || !c.DivergedAt.IsZero()) {
			refusal, err = e.refuse(ctx, k, self, c, at, v, authorized)
			return err
		}
		h, err := e.head(ctx, self, stream)
		if err != nil {
			return err
		}
		page = Page{Origin: self, StreamID: h.StreamID, PreviousStreamID: h.PreviousStreamID, PreviousID: at.ID}
		stop, err := paused(ctx, k, stream, caller.InstanceID)
		if err != nil {
			return err
		}
		var sent int64
		if !stop {
			entries, err := e.Store.Outbox().Read(ctx, self, stream, at.Seq, limit)
			if err != nil {
				return fmt.Errorf("read %s after %d: %w", stream, at.Seq, err)
			}
			if at.Seq < h.LastSeq && (len(entries) == 0 || entries[0].Seq != at.Seq+1) {
				if err := e.flag(ctx, self, caller.InstanceID, stream, at.Seq); err != nil {
					return err
				}
				refusal = ErrGone
				return nil
			}
			if n := len(entries); n > 0 {
				sent = entries[n-1].Seq
				page.PreviousID = entries[0].PrevID
				if sent < h.LastSeq {
					page.NextAfter = sent
				}
			}
			page.Entries, err = selectEntries(ctx, k, stream, caller.InstanceID, entries)
			if err != nil {
				return err
			}
		}
		return e.acknowledge(ctx, self, c, at.Seq, sent, adopted)
	})
	if err != nil {
		return Page{}, fmt.Errorf("serve %s to %s: %w", stream, caller.InstanceID, err)
	}
	return page, refusal
}

// refuse answers a position Events does not serve: one that is foreign, or
// any on a diverged cursor. What it records commits with the refusal.
func (e *Engine) refuse(
	ctx context.Context, k Kind, self string, c outbox.PeerCursor, at outbox.StreamPosition, v verdict, authorized bool,
) (refusal, err error) {
	peer, stream := c.PeerInstanceID, c.Stream
	if v == foreign && replaced(c, at) {
		// Marking here would undo the recovery for a poll that was sent
		// before the caller adopted the snapshot and got its turn after the
		// acknowledgement (#2810). DIVERGED without a mark would leave a
		// caller restored to that same position refused for good with
		// nothing recorded here. The request cannot tell the two apart; the
		// caller's first snapshot request can, since it reports the position
		// held when it is sent. No flag is set: a caller that has moved on
		// starts no run that would clear it.
		return ErrGone, nil
	}
	if v == foreign {
		if err := e.markSender(ctx, k, peer, stream, at); err != nil {
			return nil, err
		}
	}
	if !authorized {
		return &DivergedError{At: at, Message: divergenceMessage(senderDivergence, k, stream, peer, at)}, nil
	}
	if err := e.flag(ctx, self, peer, stream, at.Seq); err != nil {
		return nil, err
	}
	return ErrGone, nil
}

func (e *Engine) acceptReceipt(ctx context.Context, c outbox.PeerCursor, at outbox.StreamPosition, authorized bool, v verdict) (bool, error) {
	if !authorized || at.Receipt == "" || v == foreign {
		return false, nil
	}
	ok, err := e.Store.Outbox().AcknowledgeSnapshot(ctx, c.PeerInstanceID, c.Stream, at, e.now())
	if err != nil {
		return false, fmt.Errorf("acknowledge snapshot of %s: %w", c.Stream, err)
	}
	return ok, nil
}

func (e *Engine) acknowledge(ctx context.Context, self string, c outbox.PeerCursor, after, sent int64, adopted bool) error {
	peer, stream := c.PeerInstanceID, c.Stream
	if sent > c.SentSeq || !adopted && (c.LastSent.IsZero() || c.AckedSeq < after || c.LastError != "" || !c.ResetRequestedAt.IsZero()) {
		if err := e.Store.Outbox().RaiseCursor(ctx, peer, stream, after, sent, e.now()); err != nil {
			return fmt.Errorf("store peer %s cursor on %s: %w", peer, stream, err)
		}
	}
	if err := e.Store.Resyncs().Clear(ctx, self, peer, stream); err != nil {
		return fmt.Errorf("clear %s's full-sync flag on %s: %w", peer, stream, err)
	}
	return nil
}

// PullFrom reads peer's entries on stream after this instance's applied
// position and applies them, a page at a time (PullKind), for a peer this
// instance pulls from because the peer cannot push to it. A 410 starts a
// full sync of the stream, unless the applied position moved while the
// pull was in flight, and a stream being resynchronised is left to
// it. A peer this instance does not pull from, or may not receive the
// stream from, is not asked.
func (e *Engine) PullFrom(ctx context.Context, peerID, stream string) error {
	p, ok, err := e.peer(ctx, peerID)
	if err != nil || !ok || !p.Pulls() {
		return err
	}
	k, err := e.authorize(ctx, p, stream, Receive)
	if errors.Is(err, ErrNoStream) || errors.Is(err, ErrRefused) {
		return nil
	} else if err != nil {
		return err
	}
	self, err := e.self(ctx)
	if err != nil {
		return err
	}
	if _, busy, err := e.flagged(ctx, peerID, self, stream); err != nil || busy {
		return err
	}
	for range runBatches {
		m, err := e.Store.Outbox().Applied(ctx, peerID, stream)
		if err != nil {
			return fmt.Errorf("applied position on %s: %w", stream, err)
		}
		page, err := e.Remote.Pull(ctx, p, stream, m.Position(), e.batch())
		if errors.Is(err, ErrGone) {
			moved, err := e.departed(ctx, peerID, stream, m.Position())
			if err != nil {
				return err
			}
			if moved {
				return e.enqueue(ctx, PullKind, item{Peer: peerID, Stream: stream})
			}
			_, err = e.startResync(ctx, peerID, stream, false, false)
			return err
		}
		if err != nil {
			return e.markReceiver(ctx, k, peerID, stream, fmt.Errorf("pull %s from %s: %w", stream, peerID, err))
		}
		if len(page.Entries) == 0 {
			return nil
		}
		if err := consecutive(m.Expect(), page.Entries); err != nil {
			return fmt.Errorf("pull %s from %s: %w", stream, peerID, err)
		}
		if err := e.applyFrom(ctx, p, k, stream, page, false); err != nil {
			return err
		}
		if page.NextAfter == 0 {
			return nil
		}
	}
	return e.enqueue(ctx, PullKind, item{Peer: peerID, Stream: stream})
}
