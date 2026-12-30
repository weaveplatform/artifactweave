package sync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"

	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
)

// sha256Hex is a blob reference's form on the wire.
var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Append records a change for this instance's peers: it stores e as the
// next entry of its stream, with this instance as origin and, unless e
// carries one, the clock's time, and starts the dispatcher of every
// subscriber this instance pushes to. Call it inside the transaction that
// makes the change, so an entry exists exactly when its change commits
// (decision 0021) and a rolled-back change is never delivered. The stream
// must be of a registered kind; its payload, when present, a JSON object.
func (e *Engine) Append(ctx context.Context, en outbox.OutboxEntry) (outbox.OutboxEntry, error) {
	k, ok := e.Kinds.For(en.Stream)
	if !ok {
		return outbox.OutboxEntry{}, fmt.Errorf("stream %q is of no registered kind: %w", en.Stream, kernel.ErrInvalid)
	}
	if err := validEntry(en); err != nil {
		return outbox.OutboxEntry{}, err
	}
	self, err := e.self(ctx)
	if err != nil {
		return outbox.OutboxEntry{}, err
	}
	en.Origin, en.Seq, en.Created = self, 0, e.now()
	if en.Time == (outbox.HLC{}) {
		en.Time = e.tick()
	} else {
		e.observe(en.Time)
	}
	stored, err := e.Store.Outbox().Append(ctx, en)
	if err != nil {
		return outbox.OutboxEntry{}, fmt.Errorf("append to %s: %w", en.Stream, err)
	}
	subs, err := recipients(ctx, k, en.Stream)
	if err != nil {
		return outbox.OutboxEntry{}, fmt.Errorf("stream %s recipients: %w", en.Stream, err)
	}
	for _, id := range subs {
		p, ok, err := e.peer(ctx, id)
		if err != nil {
			return outbox.OutboxEntry{}, err
		}
		if ok && p.Pushes() && holds(p, k, Send) {
			if err := e.enqueue(ctx, SendKind, item{Peer: id, Stream: en.Stream}); err != nil {
				return outbox.OutboxEntry{}, err
			}
		}
	}
	return stored, nil
}

// validEntry checks what the wire carries: an event type, a payload that
// is a JSON object, and a blob reference of 64 lowercase hex digits with a
// size that is not negative.
func validEntry(en outbox.OutboxEntry) error {
	switch {
	case en.EventType == "":
		return fmt.Errorf("an entry needs an event type: %w", kernel.ErrInvalid)
	case len(en.Payload) > 0 && !jsonObject(en.Payload):
		return fmt.Errorf("an entry's payload must be a JSON object: %w", kernel.ErrInvalid)
	case en.BlobSHA256 != "" && !sha256Hex.MatchString(en.BlobSHA256):
		return fmt.Errorf("an entry's blob must be 64 lowercase hex digits: %w", kernel.ErrInvalid)
	case en.BlobSize < 0, en.BlobSHA256 == "" && en.BlobSize != 0:
		return fmt.Errorf("an entry's blob size must be a size of its blob: %w", kernel.ErrInvalid)
	}
	return nil
}

func jsonObject(b []byte) bool {
	var m map[string]json.RawMessage
	return json.Unmarshal(b, &m) == nil && m != nil
}

// Dispatch pushes stream's entries after peer's acknowledged position, a
// batch at a time, and stores each answered position as the cursor
// (SendKind). On 409 it resumes from the sequence the peer expects. A
// failure is recorded on the cursor and returned, and the queue retries it
// with back-off. A peer that pulls, has no record or is not granted the
// stream is not pushed to. Nor is one flagged for a full sync: a snapshot
// was taken for it, or it is behind the pruned floor, which flags it. Such
// a peer is pushed only the first entry still held, which it refuses with
// 409 and which makes it probe this instance, find the gap and resync
// (Resync); a peer that accepts it was lined up after all, and is sent to
// again.
func (e *Engine) Dispatch(ctx context.Context, peerID, stream string) error {
	p, ok, err := e.peer(ctx, peerID)
	if err != nil || !ok || !p.Pushes() {
		return err
	}
	k, err := e.authorize(ctx, p, stream, Send)
	if errors.Is(err, ErrNoStream) || errors.Is(err, ErrRefused) {
		return nil
	} else if err != nil {
		return err
	}
	if stop, err := paused(ctx, k, stream, peerID); err != nil || stop {
		return err
	}
	self, err := e.self(ctx)
	if err != nil {
		return err
	}
	return e.dispatchTo(ctx, self, p, k, stream)
}

// A distribution stream can disappear between any two batches, or while
// waiting for a reply. Its owner serialises each local phase with retirement.
// Neither a push nor a divergence notice runs inside that transaction.
func (e *Engine) withDelivery(ctx context.Context, k Kind, key item, fn func(context.Context) error) error {
	if _, ok := k.(DeliveryLocker); !ok {
		return fn(ctx)
	}
	err := e.Store.Tx(ctx, func(ctx context.Context) error {
		if err := lockDelivery(ctx, k, key.Peer, key.Stream, Send); errors.Is(err, ErrNoStream) {
			return nil
		} else if err != nil {
			return err
		}
		return fn(ctx)
	})
	if err != nil {
		return fmt.Errorf("deliver %s to %s: %w", key.Stream, key.Peer, err)
	}
	return nil
}

func (e *Engine) dispatchTo(ctx context.Context, self string, p model.Peer, k Kind, stream string) error {
	key := item{Peer: p.InstanceID, Stream: stream}
	for range runBatches {
		var send delivery
		err := e.withDelivery(ctx, k, key, func(ctx context.Context) error {
			return e.preparePush(ctx, self, k, key, &send)
		})
		if err != nil {
			return err
		}
		if !send.cursor.DivergedAt.IsZero() {
			return e.sendNotice(ctx, self, p, send.cursor)
		}
		if send.batch.FromSeq == 0 {
			return nil
		}
		at, pushErr := e.Remote.Push(ctx, p, send.batch)
		var conflict *ConflictError
		var diverged *DivergedError
		switch {
		case errors.As(pushErr, &conflict):
			at = conflict.At
		case errors.As(pushErr, &diverged):
			at = diverged.At
		case send.notify && errors.Is(pushErr, ErrBusy):
			return nil
		case pushErr != nil:
			return e.pushFailed(ctx, k, send.cursor, pushErr)
		}
		var more, stale bool
		var notice *outbox.PeerCursor
		err = e.withDelivery(ctx, k, key, func(ctx context.Context) error {
			v, err := e.verifyPush(ctx, key.Peer, send.batch, at, pushErr)
			if err != nil {
				return err
			}
			if v == foreign || diverged != nil {
				c, err := e.cursor(ctx, key.Peer, stream)
				if err != nil {
					return err
				}
				if stale = overtaken(send.cursor, c, at); stale {
					return nil
				}
				if err := e.markSender(ctx, k, key.Peer, stream, at); err != nil {
					return err
				}
				c, err = e.cursor(ctx, key.Peer, stream)
				notice = &c
				return err
			}
			more = !send.notify
			return e.acknowledgePush(ctx, k, key, send, at.Seq, pushErr)
		})
		if err != nil {
			return err
		}
		if stale {
			return e.enqueue(ctx, SendKind, key)
		}
		if notice != nil {
			return e.sendNotice(ctx, self, p, *notice)
		}
		if !more {
			return nil
		}
	}
	// More remain: the next run continues, after any other due work.
	return e.enqueue(ctx, SendKind, key)
}

type delivery struct {
	cursor outbox.PeerCursor
	batch  Batch
	notify bool // Send just the first retained entry to make the receiver probe a gap.
}

func (e *Engine) preparePush(ctx context.Context, self string, k Kind, key item, send *delivery) error {
	peer, stream := key.Peer, key.Stream
	c, err := e.cursor(ctx, peer, stream)
	if err != nil {
		return err
	}
	send.cursor = c
	if !c.DivergedAt.IsZero() {
		return nil
	}
	h, err := e.head(ctx, self, stream)
	if err != nil {
		return fmt.Errorf("stream %s head: %w", stream, err)
	}
	_, checked := e.checked.Load(key)
	batch := Batch{Origin: self, Stream: stream, StreamID: h.StreamID, PreviousStreamID: h.PreviousStreamID, FromSeq: h.LastSeq + 1, PreviousID: h.LastID}
	if c.AckedSeq >= h.LastSeq {
		if !checked {
			send.batch = batch
		}
		return nil
	}
	entries, err := e.Store.Outbox().Read(ctx, self, stream, c.AckedSeq, e.batch())
	if err != nil {
		return fmt.Errorf("read %s after %d: %w", stream, c.AckedSeq, err)
	}
	_, held, err := e.flagged(ctx, self, peer, stream)
	if err != nil {
		return err
	}
	switch {
	case held && !checked:
		// A backup can retain the snapshot flag taken just before the
		// receiver's catch-up acknowledgement. Check without sending
		// entries across a snapshot that might still be in progress.
		send.batch = batch
		return nil
	case len(entries) == 0 || entries[0].Seq != c.AckedSeq+1:
		if err := e.flag(ctx, self, peer, stream, c.AckedSeq); err != nil {
			return err
		}
		if len(entries) == 0 {
			if !checked {
				send.batch = batch
			}
			return nil
		}
		send.notify = true
		entries = entries[:1]
	case held:
		return nil
	}
	if batch.Entries, err = selectEntries(ctx, k, stream, peer, entries); err != nil {
		return err
	}
	if send.notify {
		entries = batch.Entries
	}
	batch.FromSeq, batch.PreviousID = entries[0].Seq, entries[0].PrevID
	send.batch = batch
	send.cursor, err = e.sent(ctx, c, entries)
	return err
}

func (e *Engine) acknowledgePush(ctx context.Context, k Kind, key item, send delivery, seq int64, pushErr error) error {
	// A re-added peer can already hold the oldest retained entry. Its
	// verified position closes the flagged gap without a snapshot.
	if send.notify && seq < send.batch.FromSeq {
		return nil
	}
	if err := e.Store.Outbox().MoveCursor(ctx, key.Peer, key.Stream, seq, e.now()); err != nil {
		return fmt.Errorf("store peer %s cursor on %s: %w", key.Peer, key.Stream, err)
	}
	if !send.notify {
		if len(send.batch.Entries) == 0 {
			checked := func() { e.checked.Store(key, struct{}{}) }
			if _, ok := k.(DeliveryLocker); ok {
				e.Store.AfterCommit(ctx, checked)
			} else {
				checked()
			}
		}
		return e.unflagCaughtUp(ctx, send.batch.Origin, key.Peer, key.Stream, send.cursor.AckedSeq, pushErr)
	}
	if err := e.Store.Resyncs().Clear(ctx, send.batch.Origin, key.Peer, key.Stream); err != nil {
		return fmt.Errorf("clear %s's full-sync flag on %s: %w", key.Peer, key.Stream, err)
	}
	return e.enqueue(ctx, SendKind, key)
}

// A successful push is direct evidence for its exact last entry even if
// retention removed it in flight. A 409 is only the peer's claim and must
// always be checked against the current head and retained history.
func (e *Engine) verifyPush(ctx context.Context, peer string, b Batch, at outbox.StreamPosition, pushErr error) (verdict, error) {
	if pushErr == nil && len(b.Entries) > 0 {
		last := b.Entries[len(b.Entries)-1]
		if at.Seq == last.Seq {
			if at.StreamID != b.StreamID {
				return foreign, nil
			}
			return compareID(at.ID, last.ID), nil
		}
		if at.Seq < last.Seq {
			return foreign, nil
		}
	}
	return e.verify(ctx, b.Origin, peer, b.Stream, at)
}

// unflagCaughtUp clears the receiver's full-sync flag that a prune set
// while this dispatcher's push was in flight. The dispatcher read the flag
// before pushing, so a prune between that read and the push flags the
// receiver at the position the push started from, with the entries it
// lacked already on their way. When the receiver applies them, nothing
// lies between its position and the stream: a flag at or below from no
// longer marks a gap, and left in place it would hold every later entry
// back with no full sync to clear it (the receiver never refuses a push,
// so it never probes). pushErr is the push's own result: an entry refused
// with 409 says nothing about the gap.
func (e *Engine) unflagCaughtUp(ctx context.Context, self, peerID, stream string, from int64, pushErr error) error {
	if pushErr != nil {
		return nil
	}
	f, held, err := e.flagged(ctx, self, peerID, stream)
	if err != nil || !held || f.Position > from {
		return err
	}
	if err := e.Store.Resyncs().Clear(ctx, self, peerID, stream); err != nil {
		return fmt.Errorf("clear %s's full-sync flag on %s: %w", peerID, stream, err)
	}
	return nil
}

// sent records on c that entries are being sent, and returns c as stored.
func (e *Engine) sent(ctx context.Context, c outbox.PeerCursor, entries []outbox.OutboxEntry) (outbox.PeerCursor, error) {
	if len(entries) == 0 || entries[len(entries)-1].Seq <= c.SentSeq {
		return c, nil
	}
	c.Sent(entries[len(entries)-1].Seq)
	if err := e.Store.Outbox().RaiseCursorSent(ctx, c.PeerInstanceID, c.Stream, c.SentSeq); err != nil {
		return c, fmt.Errorf("store peer %s cursor on %s: %w", c.PeerInstanceID, c.Stream, err)
	}
	return c, nil
}

// pushFailed lets a stream kind end its exchange after a verified stream
// refusal. A kind that keeps the stream records and retries the failure
// as usual.
func (e *Engine) pushFailed(ctx context.Context, k Kind, c outbox.PeerCursor, err error) error {
	if errors.Is(err, ErrNoStream) || errors.Is(err, ErrRefused) {
		if owner, ok := k.(interface {
			PushRefused(context.Context, string, string) (bool, error)
		}); ok {
			handled, handleErr := owner.PushRefused(ctx, c.PeerInstanceID, c.Stream)
			if handleErr != nil {
				return errors.Join(err, handleErr)
			}
			if handled {
				return nil
			}
		}
	}
	return e.fail(ctx, k, c, err)
}

// fail records err on the cursor, keeping its position, and returns it.
// A cursor the peer moved past c's position while the push was in flight,
// through a full sync's catch-up pull (acknowledge), is left as stored:
// the failure is of a position the peer has left, and writing c back
// would undo that acknowledgement and report the entries it covers as
// failed until a later push succeeds (#2122).
func (e *Engine) fail(ctx context.Context, k Kind, c outbox.PeerCursor, err error) error {
	key := item{Peer: c.PeerInstanceID, Stream: c.Stream}
	perr := e.withDelivery(ctx, k, key, func(ctx context.Context) error {
		return e.Store.Outbox().FailCursor(ctx, c.PeerInstanceID, c.Stream, c.AckedSeq, err.Error())
	})
	if perr != nil {
		return errors.Join(err, fmt.Errorf("store peer %s cursor: %w", c.PeerInstanceID, perr))
	}
	return fmt.Errorf("push %s to %s: %w", c.Stream, c.PeerInstanceID, err)
}
