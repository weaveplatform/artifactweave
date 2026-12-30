package sync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
)

const (
	senderDivergence   = "stream %s has diverged from peer %s: the peer holds entry %d (%s) of stream id %s, which this instance never sent"
	receiverDivergence = "stream %s from peer %s has diverged: this instance applied entry %d (%s) of stream id %s, which the peer does not hold"
)

func divergenceMessage(format string, k Kind, stream, peer string, at outbox.StreamPosition) string {
	message := fmt.Sprintf(format, stream, peer, at.Seq, at.ID, at.StreamID)
	if _, ok := k.(Reconciler); !ok {
		return message + "; this stream cannot be resynchronised"
	}
	return message + "; run a full sync of the stream"
}

type verdict int

const (
	fresh verdict = iota
	onStream
	foreign
)

func (e *Engine) head(ctx context.Context, self, stream string) (outbox.StreamHead, error) {
	store := e.Store.Outbox()
	h, err := store.Head(ctx, self, stream)
	if err != nil {
		return h, fmt.Errorf("read %s head: %w", stream, err)
	}
	if h.StreamID != "" {
		return h, nil
	}
	err = e.Store.Tx(ctx, func(ctx context.Context) error {
		h, err = store.Head(ctx, self, stream)
		if err != nil {
			return fmt.Errorf("lock %s head: %w", stream, err)
		}
		if h.StreamID == "" {
			h, err = store.RenewStream(ctx, self, stream)
			if err != nil {
				return fmt.Errorf("assign %s identity: %w", stream, err)
			}
		}
		return nil
	})
	if err != nil {
		return h, fmt.Errorf("initialize %s: %w", stream, err)
	}
	return h, nil
}

// verify reads the head after the peer has reported its position. A
// concurrent snapshot may include entries appended while a push was in flight.
func (e *Engine) verify(ctx context.Context, self, peer, stream string, at outbox.StreamPosition) (verdict, error) {
	h, err := e.head(ctx, self, stream)
	if err != nil {
		return foreign, fmt.Errorf("stream %s head: %w", stream, err)
	}
	switch {
	case at.Seq == 0 && at.StreamID == "":
		return fresh, nil
	case at.StreamID == "" || at.Seq > h.LastSeq || at.Seq < 0 || at.StreamID != h.StreamID && at.StreamID != h.PreviousStreamID:
		return foreign, nil
	case at.Seq == h.LastSeq:
		return compareID(at.ID, h.LastID), nil
	case at.Seq == 0:
		return compareID(at.ID, ""), nil
	}
	entries, err := e.Store.Outbox().Read(ctx, self, stream, at.Seq-1, 1)
	if err != nil {
		return foreign, fmt.Errorf("verify %s entry %d: %w", stream, at.Seq, err)
	}
	if len(entries) != 0 && entries[0].Seq == at.Seq {
		return compareID(at.ID, entries[0].ID), nil
	}
	c, err := e.cursor(ctx, peer, stream)
	if err != nil {
		return foreign, err
	}
	// An operator reset pins its exact checkpoint even if pruning removes the
	// entry before the receiver adopts it. Events separately checks reset authority
	// and consumes the matching receipt with the acknowledgement.
	if at.Receipt != "" && c.ResetCheckpoint == at {
		return onStream, nil
	}
	if c.LastSent.IsZero() || at.Seq <= c.AckedSeq {
		return onStream, nil
	}
	// An ordinary snapshot may have been adopted after pruning and before
	// another write displaced its checkpoint as the head. It cannot reset
	// divergence or substitute for an operator receipt.
	if at.Receipt != "" || !c.DivergedAt.IsZero() {
		return foreign, nil
	}
	sn, err := e.Store.Snapshots().SnapshotFor(ctx, peer, stream)
	if errors.Is(err, kernel.ErrNotFound) {
		return foreign, nil
	}
	if err != nil {
		return foreign, fmt.Errorf("verify %s snapshot for %s: %w", stream, peer, err)
	}
	if sn.Receipt != "" || sn.StreamID != at.StreamID || sn.Sequence != at.Seq {
		return foreign, nil
	}
	return compareID(at.ID, sn.SequenceID), nil
}

func compareID(left, right string) verdict {
	if left == right {
		return onStream
	}
	return foreign
}

// replaced reports the position a completed recovery of c replaced: the one
// its divergence was recorded at, on a cursor an adopted snapshot has since
// cleared. Only that acknowledgement clears DivergedAt, and it keeps the
// notice's position. The entry id is not kept, and need not be: a match
// refuses nothing by itself, it only moves the judgement to an exchange
// that is known to follow the recovery.
func replaced(c outbox.PeerCursor, at outbox.StreamPosition) bool {
	return c.DivergedAt.IsZero() && c.NoticeStreamID != "" && at.StreamID == c.NoticeStreamID && at.Seq == c.NoticeSeq
}

// overtaken reports a push answer that a recovery overtook: the peer
// reported the position that recovery replaced, and the cursor read when
// the push was prepared does not show the recovery yet. The peer answered
// before it adopted the snapshot, so its answer says nothing about where it
// is now, and marking on it would undo the recovery (#2810). The push is
// sent again instead, and that answer is judged: a peer restored to the
// replaced position after the recovery gives the same answer to a push
// prepared after it, which is marked. Every acknowledgement stores its
// time, so LastSent also tells a second recovery from the same position.
func overtaken(prepared, now outbox.PeerCursor, at outbox.StreamPosition) bool {
	return replaced(now, at) &&
		(prepared.NoticeStreamID != now.NoticeStreamID || prepared.NoticeSeq != now.NoticeSeq || !prepared.LastSent.Equal(now.LastSent))
}

// departed reports whether this instance's applied position on peer's
// stream has moved from sent, the position a pull answered 410 carried.
// A snapshot adopted while the pull was in flight owns the new position,
// and the 410 was for the one it replaced: starting a full sync on it
// would repeat the one just finished.
func (e *Engine) departed(ctx context.Context, peer, stream string, sent outbox.StreamPosition) (bool, error) {
	m, err := e.Store.Outbox().Applied(ctx, peer, stream)
	if err != nil {
		return false, fmt.Errorf("applied position on %s: %w", stream, err)
	}
	return m.Position() != sent, nil
}

func (e *Engine) warn(ctx context.Context, msg string) {
	log := e.Log
	if log == nil {
		log = slog.Default()
	}
	e.Store.AfterCommit(ctx, func() { log.WarnContext(ctx, msg) })
}

func (e *Engine) markSender(ctx context.Context, k Kind, peer, stream string, at outbox.StreamPosition) error {
	msg := divergenceMessage(senderDivergence, k, stream, peer, at)
	first, err := e.Store.Outbox().MarkCursorDiverged(ctx, peer, stream, e.now(), msg, at)
	if err != nil {
		return fmt.Errorf("record divergence on %s: %w", stream, err)
	}
	if first {
		e.warn(ctx, msg)
	}
	return nil
}

// markReceiver runs after an entry's apply transaction rolled back. A
// snapshot that moved the marker in between owns the new position.
func (e *Engine) markReceiver(ctx context.Context, k Kind, peer, stream string, err error) error {
	var d *DivergedError
	if !errors.As(err, &d) {
		return err
	}
	var result error
	store := e.Store.Outbox()
	saveErr := e.Store.Tx(ctx, func(ctx context.Context) error {
		m, err := store.LockApplied(ctx, peer, stream)
		if err != nil {
			return fmt.Errorf("read applied marker: %w", err)
		}
		at := m.Position()
		if at.StreamID != d.At.StreamID || at.Seq != d.At.Seq || at.ID != d.At.ID {
			result = &ConflictError{Expected: m.Expect(), At: at}
			return nil
		}
		msg := divergenceMessage(receiverDivergence, k, stream, peer, at)
		if m.DivergedAt.IsZero() {
			if err := store.MarkAppliedDiverged(ctx, peer, stream, e.now(), msg); err != nil {
				return fmt.Errorf("record divergence from %s: %w", peer, err)
			}
			e.warn(ctx, msg)
		} else {
			msg = m.DivergedMessage
		}
		result = &DivergedError{At: at, Message: msg}
		return nil
	})
	if saveErr != nil {
		return fmt.Errorf("mark divergence from %s: %w", peer, saveErr)
	}
	return result
}

func (e *Engine) requestCurrent(ctx context.Context, c outbox.PeerCursor) (bool, error) {
	if c.ResetRequestedAt.IsZero() {
		return false, nil
	}
	if c.ResetRequestedAt.After(e.started) {
		return true, nil
	}
	if err := e.Store.Outbox().CancelCursorReset(ctx, c.PeerInstanceID, c.Stream, c.ResetRequestedAt); err != nil {
		return false, fmt.Errorf("expire reset on %s: %w", c.Stream, err)
	}
	return false, nil
}

func (e *Engine) sendNotice(ctx context.Context, self string, p model.Peer, c outbox.PeerCursor) error {
	if !c.NoticePending {
		return nil
	}
	_, err := e.Remote.Push(ctx, p, Batch{
		Origin: self, Stream: c.Stream, StreamID: c.NoticeStreamID, FromSeq: c.NoticeSeq + 1, DivergenceNotice: true,
	})
	var confirmed *DivergedError
	if errors.As(err, &confirmed) {
		if err := e.Store.Outbox().ConfirmDivergenceNotice(ctx, p.InstanceID, c.Stream, c.DivergedAt); err != nil {
			return fmt.Errorf("confirm divergence notice for %s on %s: %w", p.InstanceID, c.Stream, err)
		}
	}
	// The durable pending notice is picked up by the next sweep, including
	// after a disconnect or restart. No entries accompany it.
	return nil
}
