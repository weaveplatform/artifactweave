package sync

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
)

// Snapshot serves the peer API's GET streams/{stream}/snapshot: a page of
// up to limit items of this instance's stream, in order of key, as they
// were at the snapshot's sequence. Without a cursor it takes a new snapshot
// for caller, replacing caller's earlier one of the stream; with one it
// continues the snapshot the cursor names. ErrNoStream or ErrRefused when
// caller may not receive the stream from here; ErrNoSnapshot when the
// stream's kind takes none; kernel.ErrInvalid for a limit outside 1 to
// MaxBatch, or a cursor that is malformed or was issued for another stream
// or caller; ErrGone when an ordinary snapshot is no longer kept. A reset
// that lost its authority or checkpoint returns a DivergedError.
func (e *Engine) Snapshot(ctx context.Context, caller model.Peer, stream, cursor string, at outbox.StreamPosition, limit int) (SnapshotPage, error) {
	k, err := e.authorize(ctx, caller, stream, Send)
	if err != nil {
		return SnapshotPage{}, err
	}
	if limit < 1 || limit > MaxBatch {
		return SnapshotPage{}, fmt.Errorf("limit must be 1 to %d: %w", MaxBatch, kernel.ErrInvalid)
	}
	sp, ok := k.(SnapshotProvider)
	if !ok {
		return SnapshotPage{}, ErrNoSnapshot
	}
	self, err := e.self(ctx)
	if err != nil {
		return SnapshotPage{}, err
	}
	var c snapshotCursor
	if cursor == "" {
		sn, err := e.take(ctx, self, caller.InstanceID, stream, sp, k, at)
		if err != nil {
			return SnapshotPage{}, err
		}
		c.ID = sn.ID
		if sn.Receipt == "" {
			return e.readPage(ctx, self, sn, c, limit)
		}
		c.ResetReceipt, c.FromID, c.FromStream, c.FromSeq = sn.Receipt, at.ID, at.StreamID, at.Seq
	} else {
		c, ok = parseCursor(cursor)
		if !ok {
			return SnapshotPage{}, fmt.Errorf("the cursor is malformed: %w", kernel.ErrInvalid)
		}
		if c.ResetReceipt == "" {
			sn, err := e.snapshotFor(ctx, caller.InstanceID, stream, c)
			if err != nil {
				return SnapshotPage{}, err
			}
			return e.readPage(ctx, self, sn, c, limit)
		}
	}
	return e.resetPage(ctx, self, caller.InstanceID, stream, k, c, limit)
}

func (e *Engine) snapshotFor(ctx context.Context, receiver, stream string, cursor snapshotCursor) (model.StreamSnapshot, error) {
	sn, err := e.Store.Snapshots().Snapshot(ctx, cursor.ID)
	if errors.Is(err, kernel.ErrNotFound) {
		return model.StreamSnapshot{}, ErrGone
	}
	if err != nil {
		return model.StreamSnapshot{}, fmt.Errorf("read snapshot of %s: %w", stream, err)
	}
	if sn.Receiver != receiver || sn.Stream != stream || (sn.Receipt == "") != (cursor.ResetReceipt == "") {
		return model.StreamSnapshot{}, fmt.Errorf("the cursor does not match the snapshot, stream or caller: %w", kernel.ErrInvalid)
	}
	return sn, nil
}

// The operator can cancel or replace a reset between pages. Lock its cursor
// through the page read, including the first page after take commits. Commit
// expiry before returning the refusal so it survives the failed run.
func (e *Engine) resetPage(ctx context.Context, self, receiver, stream string, k Kind, cursor snapshotCursor, limit int) (SnapshotPage, error) {
	var page SnapshotPage
	var refused bool
	err := e.Store.Tx(ctx, func(ctx context.Context) error {
		c, err := e.cursor(ctx, receiver, stream)
		if err != nil {
			return err
		}
		active, err := e.requestCurrent(ctx, c)
		if err != nil {
			return err
		}
		sn, err := e.snapshotFor(ctx, receiver, stream, cursor)
		if err != nil && !errors.Is(err, ErrGone) {
			return err
		}
		checkpoint := outbox.StreamPosition{StreamID: sn.StreamID, Seq: sn.Sequence, ID: sn.SequenceID, Receipt: sn.Receipt}
		if active && err == nil && c.ResetCheckpoint == checkpoint && cursor.ResetReceipt == sn.Receipt {
			page, err = e.readPage(ctx, self, sn, cursor, limit)
			if !errors.Is(err, ErrGone) {
				page.ResetForced = c.ResetForced
				return err
			}
		}
		refused = true
		// A superseded cursor must not revoke a newer operator's request.
		if active && c.ResetCheckpoint.Receipt == cursor.ResetReceipt {
			if err := e.Store.Outbox().CancelCursorReset(ctx, receiver, stream, c.ResetRequestedAt); err != nil {
				return fmt.Errorf("cancel expired snapshot on %s: %w", stream, err)
			}
		}
		return nil
	})
	if err != nil {
		return SnapshotPage{}, fmt.Errorf("serve reset page of %s: %w", stream, err)
	}
	if refused {
		at := outbox.StreamPosition{StreamID: cursor.FromStream, Seq: cursor.FromSeq, ID: cursor.FromID}
		return SnapshotPage{}, &DivergedError{At: at, Message: divergenceMessage(senderDivergence, k, stream, receiver, at)}
	}
	return page, nil
}

func (e *Engine) readPage(ctx context.Context, self string, sn model.StreamSnapshot, cursor snapshotCursor, limit int) (SnapshotPage, error) {
	stream := sn.Stream
	// One more than the page says whether another follows.
	entries, err := e.Store.Snapshots().SnapshotEntries(ctx, sn.ID, cursor.After, limit+1)
	if err != nil {
		return SnapshotPage{}, fmt.Errorf("read snapshot of %s: %w", stream, err)
	}
	// The same cursor without its position: the snapshot from its start,
	// under the checks every later page of it passes.
	first := cursor
	first.After = ""
	page := SnapshotPage{
		Origin: self, Stream: stream, Sequence: sn.Sequence, StreamID: sn.StreamID, SequenceID: sn.SequenceID,
		Receipt: sn.Receipt, Entries: entries, FirstCursor: first.String(),
	}
	if len(entries) > limit {
		page.Entries = entries[:limit]
		cursor.After = entries[limit-1].Key
		page.NextCursor = cursor.String()
	}
	if err := e.Store.Snapshots().ReadSnapshot(ctx, sn.ID, e.now()); errors.Is(err, kernel.ErrNotFound) {
		// Pruned while this page was read: its next cursor would be gone.
		return SnapshotPage{}, ErrGone
	} else if err != nil {
		return SnapshotPage{}, fmt.Errorf("read snapshot of %s: %w", stream, err)
	}
	return page, nil
}

// take copies stream's items as they are now, with the stream's sequence,
// into a snapshot for receiver, a page at a time so memory stays bounded.
//
// The receiver is flagged first, in a transaction of its own, so a
// dispatcher stops pushing to it: a dispatcher reads its entries and then
// the flag, and one that saw no flag read only entries committed before
// the sequence below was read. Nothing the receiver applies from a push
// while it resynchronises is therefore newer than the snapshot, which
// lets a forced full sync replace whatever the receiver holds.
//
// The sequence is read before the items, so the copy holds every change
// up to it. On PostgreSQL a change committed while the copy runs may show
// in it as well; the receiver then applies that change's entry again
// after the snapshot, which changes nothing, so the stream still
// converges.
func (e *Engine) take(ctx context.Context, self, receiver, stream string, sp SnapshotProvider, k Kind, at outbox.StreamPosition) (model.StreamSnapshot, error) {
	c, err := e.cursor(ctx, receiver, stream)
	if err != nil {
		return model.StreamSnapshot{}, err
	}
	if err := e.flag(ctx, self, receiver, stream, c.AckedSeq); err != nil {
		return model.StreamSnapshot{}, err
	}
	var sn model.StreamSnapshot
	var refusal *DivergedError
	err = e.Store.Tx(ctx, func(ctx context.Context) error {
		v, err := e.verify(ctx, self, receiver, stream, at)
		if err != nil {
			return err
		}
		c, err := e.cursor(ctx, receiver, stream)
		if err != nil {
			return err
		}
		authorized, err := e.requestCurrent(ctx, c)
		if err != nil {
			return err
		}
		h, err := e.head(ctx, self, stream)
		if err != nil {
			return err
		}
		reset := v == foreign || !c.DivergedAt.IsZero()
		if reset {
			if err := e.markSender(ctx, k, receiver, stream, at); err != nil {
				return err
			}
			if !authorized {
				refusal = &DivergedError{At: at, Message: divergenceMessage(senderDivergence, k, stream, receiver, at)}
				return nil
			}
			// A confirmed notice can still have a copy in flight. Retire its
			// identity even when the receiver has a matching checkpoint.
			retireNotice := c.NoticeStreamID == h.StreamID
			if retireNotice || v == foreign && at.StreamID != h.PreviousStreamID {
				h, err = e.Store.Outbox().RenewStream(ctx, self, stream)
				if err != nil {
					return fmt.Errorf("renew %s: %w", stream, err)
				}
			}
		}
		checkpoint := outbox.StreamPosition{StreamID: h.StreamID, ID: h.LastID, Seq: h.LastSeq}
		if reset {
			checkpoint.Receipt = outbox.NewID()
			if err := e.Store.Outbox().BindSnapshotReceipt(ctx, receiver, stream, checkpoint); err != nil {
				return fmt.Errorf("bind snapshot receipt: %w", err)
			}
		}
		now := e.now()
		sn, err = e.Store.Snapshots().CreateSnapshot(ctx, model.StreamSnapshot{
			Stream: stream, Receiver: receiver, Sequence: h.LastSeq, Taken: now, Read: now,
			StreamID: h.StreamID, SequenceID: h.LastID, Receipt: checkpoint.Receipt,
		})
		if err != nil {
			return fmt.Errorf("take snapshot of %s: %w", stream, err)
		}
		return e.copySnapshot(ctx, self, receiver, stream, sp, sn.ID)
	})
	if err != nil {
		return model.StreamSnapshot{}, err //nolint:wrapcheck // the callback names its failures
	}
	if refusal != nil {
		return model.StreamSnapshot{}, refusal
	}
	return sn, nil
}

func (e *Engine) copySnapshot(ctx context.Context, self, receiver, stream string, sp SnapshotProvider, id int64) error {
	sel, _ := sp.(Selector)
	if sel != nil {
		if err := sel.SnapshotTaken(ctx, stream, receiver); err != nil {
			return fmt.Errorf("take snapshot of %s for %s: %w", stream, receiver, err)
		}
	}
	after := ""
	for {
		items, err := sp.SnapshotItems(ctx, self, stream, after, MaxBatch)
		if err != nil {
			return fmt.Errorf("list %s for a snapshot: %w", stream, err)
		}
		if err := validSnapshot(after, items); err != nil {
			return fmt.Errorf("list %s for a snapshot: %w", stream, err)
		}
		if len(items) == 0 {
			return nil
		}
		// The page's own length says whether another follows, whatever
		// the receiver's selection leaves of it.
		full := len(items) == MaxBatch
		next := items[len(items)-1].Key
		if sel != nil {
			if items, err = sel.SelectItems(ctx, stream, receiver, items); err != nil {
				return fmt.Errorf("select %s for %s: %w", stream, receiver, err)
			}
			if err := validSnapshot(after, items); err != nil {
				return fmt.Errorf("select %s for %s: %w", stream, receiver, err)
			}
		}
		if len(items) > 0 {
			if err := e.Store.Snapshots().AddSnapshotEntries(ctx, id, items); err != nil {
				return fmt.Errorf("take snapshot of %s: %w", stream, err)
			}
		}
		if !full {
			return nil
		}
		after = next
	}
}

// validSnapshot checks a page of snapshot entries: keys in strictly
// increasing byte order after after, and each entry one the wire carries.
func validSnapshot(after string, entries []model.SnapshotEntry) error {
	if err := ordered(after, entries); err != nil {
		return err
	}
	for _, en := range entries {
		if err := validSnapshotEntry(en); err != nil {
			return fmt.Errorf("snapshot entry %q: %w", en.Key, err)
		}
	}
	return nil
}

// ordered checks that keys are not empty and increase, in byte order,
// after after: the diff walks the snapshot and the receiver's items side
// by side, and an item out of order would be taken for one the other side
// lacks.
func ordered(after string, entries []model.SnapshotEntry) error {
	prev := after
	for i, en := range entries {
		if en.Key == "" || en.Key <= prev {
			return fmt.Errorf("item %d: keys must increase after %q: %w", i, prev, kernel.ErrInvalid)
		}
		prev = en.Key
	}
	return nil
}

// validSnapshotEntry checks what the wire carries: an origin, a payload
// that is a JSON object, and a blob reference of 64 lowercase hex digits
// with a size that is not negative; a tombstone has neither.
func validSnapshotEntry(en model.SnapshotEntry) error {
	switch {
	case en.Origin == "":
		return fmt.Errorf("an entry needs the origin of its change: %w", kernel.ErrInvalid)
	case len(en.Payload) > 0 && !jsonObject(en.Payload):
		return fmt.Errorf("an entry's payload must be a JSON object: %w", kernel.ErrInvalid)
	case en.BlobSHA256 != "" && !sha256Hex.MatchString(en.BlobSHA256):
		return fmt.Errorf("an entry's blob must be 64 lowercase hex digits: %w", kernel.ErrInvalid)
	case en.BlobSize < 0, en.BlobSHA256 == "" && en.BlobSize != 0:
		return fmt.Errorf("an entry's blob size must be a size of its blob: %w", kernel.ErrInvalid)
	case en.Deleted && (len(en.Payload) > 0 || en.BlobSHA256 != ""):
		return fmt.Errorf("a tombstone has no payload or blob: %w", kernel.ErrInvalid)
	}
	return nil
}

// snapshotCursor is a snapshot page's next_cursor: the snapshot and the
// last key served. It is opaque to the caller, who may not edit it; one
// that names another caller's snapshot is refused by the snapshot's
// receiver, so guessing ids reads nothing.
type snapshotCursor struct {
	ID    int64  `json:"s"`
	After string `json:"k"`
	// The original position is for a continuation's DIVERGED response.
	// Authority always comes from the sender's stored receipt and checkpoint.
	ResetReceipt string `json:"r,omitempty"`
	FromID       string `json:"i,omitempty"`
	FromStream   string `json:"o,omitempty"`
	FromSeq      int64  `json:"n,omitempty"`
}

func (c snapshotCursor) String() string {
	b, _ := json.Marshal(c) //nolint:errchkjson // an integer and a string
	return base64.RawURLEncoding.EncodeToString(b)
}

func parseCursor(s string) (snapshotCursor, bool) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return snapshotCursor{}, false
	}
	var c snapshotCursor
	if err := json.Unmarshal(b, &c); err != nil || c.ID <= 0 {
		return snapshotCursor{}, false
	}
	return c, true
}
