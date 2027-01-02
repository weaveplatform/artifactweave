package inmem

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
)

// The tables have the SQL tables' names.
const (
	tOutbox        = "outbox"
	tOutboxSeqs    = "outbox_sequences"
	tPeerCursors   = "peer_cursors"
	tApplied       = "applied_markers"
	tFailedFetches = "failed_blob_fetches"
)

// peersPair is a key of two strings: an origin or a peer and a stream, or a
// stream and a blob digest.
type peersPair struct{ a, b string }

// outboxKey identifies one outbox entry.
type outboxKey struct {
	origin, stream string
	seq            int64
}

// Outbox returns the federation outbox store: the outbox with its
// sequences, peer cursors, applied markers and failed blob fetches
// (decision 0021).
func (s *Store) Outbox() outbox.OutboxStore { return outboxStore{s} }

type outboxStore struct{ s *Store }

func (o outboxStore) entries() *memtx.Table[outboxKey, outbox.OutboxEntry] {
	return memtx.TableOf[outboxKey, outbox.OutboxEntry](o.s.Store, tOutbox)
}

func (o outboxStore) seqs() *memtx.Table[peersPair, outbox.StreamHead] {
	return memtx.TableOf[peersPair, outbox.StreamHead](o.s.Store, tOutboxSeqs)
}

func (o outboxStore) cursors() *memtx.Table[peersPair, outbox.PeerCursor] {
	return memtx.TableOf[peersPair, outbox.PeerCursor](o.s.Store, tPeerCursors)
}

func (o outboxStore) applied() *memtx.Table[peersPair, outbox.AppliedMarker] {
	return memtx.TableOf[peersPair, outbox.AppliedMarker](o.s.Store, tApplied)
}

func (o outboxStore) failed() *memtx.Table[peersPair, outbox.FailedBlobFetch] {
	return memtx.TableOf[peersPair, outbox.FailedBlobFetch](o.s.Store, tFailedFetches)
}

func (o outboxStore) Append(ctx context.Context, e outbox.OutboxEntry) (outbox.OutboxEntry, error) {
	var out outbox.OutboxEntry
	err := o.s.Do(ctx, func() error {
		k := peersPair{e.Origin, e.Stream}
		h, _ := o.seqs().Get(k)
		if h.StreamID == "" {
			h.StreamID = outbox.NewID()
		}
		h.Origin, h.Stream = e.Origin, e.Stream
		h.LastSeq++
		e.Seq, e.PrevID, e.ID = h.LastSeq, h.LastID, outbox.NewID()
		h.LastID = e.ID
		o.seqs().Put(k, h)
		key := outboxKey{e.Origin, e.Stream, e.Seq}
		o.entries().Put(key, e)
		out, _ = o.entries().Get(key)
		return nil
	})
	return out, err
}

func (o outboxStore) Read(
	ctx context.Context, origin, stream string, after int64, limit int,
) ([]outbox.OutboxEntry, error) {
	var out []outbox.OutboxEntry
	err := o.s.Do(ctx, func() error {
		out = o.entries().First(func(k outboxKey, _ outbox.OutboxEntry) bool {
			return k.origin == origin && k.stream == stream && k.seq > after
		}, func(a, b outbox.OutboxEntry) int { return cmp.Compare(a.Seq, b.Seq) }, limitOr(limit))
		return nil
	})
	return out, err
}

func (o outboxStore) LastSeq(ctx context.Context, origin, stream string) (int64, error) {
	h, err := o.Head(ctx, origin, stream)
	return h.LastSeq, err
}

func (o outboxStore) Head(ctx context.Context, origin, stream string) (outbox.StreamHead, error) {
	var h outbox.StreamHead
	err := o.s.Do(ctx, func() error {
		h, _ = o.seqs().Get(peersPair{origin, stream})
		h.Origin, h.Stream = origin, stream
		return nil
	})
	return h, err
}

func (o outboxStore) RenewStream(ctx context.Context, origin, stream string) (outbox.StreamHead, error) {
	var h outbox.StreamHead
	err := o.s.Do(ctx, func() error {
		key := peersPair{origin, stream}
		h, _ = o.seqs().Get(key)
		h.Origin, h.Stream = origin, stream
		h.PreviousStreamID, h.StreamID = h.StreamID, outbox.NewID()
		o.seqs().Put(key, h)
		return nil
	})
	return h, err
}

func (o outboxStore) Streams(ctx context.Context, origin string) ([]string, error) {
	var out []string
	err := o.s.Do(ctx, func() error {
		for k := range o.seqs().Rows {
			if k.a == origin {
				out = append(out, k.b)
			}
		}
		slices.Sort(out)
		return nil
	})
	return out, err
}

func (o outboxStore) Prune(ctx context.Context, origin, stream string, upTo int64) (int64, error) {
	if stream == outbox.ModuleEventStream {
		return eventStore(o).PruneAcknowledged(ctx, origin, upTo)
	}
	var n int64
	err := o.s.Do(ctx, func() error {
		n = o.entries().DeleteWhere(func(k outboxKey, _ outbox.OutboxEntry) bool {
			return k.origin == origin && k.stream == stream && k.seq <= upTo
		})
		return nil
	})
	return n, err
}

func (o outboxStore) Withhold(ctx context.Context, origin, stream string, after int64) (int64, error) {
	if err := outbox.ValidStream(stream); err != nil {
		return 0, err //nolint:wrapcheck // ValidStream names the stream
	}
	var n int64
	err := o.s.Do(ctx, func() error {
		for _, e := range o.entries().All(func(k outboxKey, _ outbox.OutboxEntry) bool {
			return k.origin == origin && k.stream == stream && k.seq > after
		}, nil) {
			o.entries().Put(outboxKey{origin, stream, e.Seq}, outbox.Withheld(e))
			n++
		}
		return nil
	})
	return n, err
}

func (o outboxStore) DeleteStream(ctx context.Context, stream string) error {
	if err := outbox.ValidStream(stream); err != nil {
		return err //nolint:wrapcheck // ValidStream names the stream
	}
	return o.s.Do(ctx, func() error {
		o.entries().DeleteWhere(func(k outboxKey, _ outbox.OutboxEntry) bool { return k.stream == stream })
		o.seqs().DeleteWhere(func(k peersPair, _ outbox.StreamHead) bool { return k.b == stream })
		o.cursors().DeleteWhere(func(k peersPair, _ outbox.PeerCursor) bool { return k.b == stream })
		o.applied().DeleteWhere(func(k peersPair, _ outbox.AppliedMarker) bool { return k.b == stream })
		o.failed().DeleteWhere(func(k peersPair, _ outbox.FailedBlobFetch) bool { return k.a == stream })
		return nil
	})
}

func (o outboxStore) changeCursor(ctx context.Context, peer, stream string, change func(*outbox.PeerCursor)) error {
	return o.s.Do(ctx, func() error {
		key := peersPair{peer, stream}
		c, _ := o.cursors().Get(key)
		c.PeerInstanceID, c.Stream = peer, stream
		change(&c)
		o.cursors().Put(key, c)
		return nil
	})
}

func (o outboxStore) RaiseCursorSent(ctx context.Context, peer, stream string, sent int64) error {
	return o.changeCursor(ctx, peer, stream, func(c *outbox.PeerCursor) { c.Sent(sent) })
}

func (o outboxStore) MoveCursor(ctx context.Context, peer, stream string, acked int64, at time.Time) error {
	return o.changeCursor(ctx, peer, stream, func(c *outbox.PeerCursor) {
		if c.DivergedAt.IsZero() {
			c.AckedSeq, c.LastSent, c.LastError = acked, at, ""
		}
	})
}

func (o outboxStore) RaiseCursor(ctx context.Context, peer, stream string, acked, sent int64, at time.Time) error {
	return o.changeCursor(ctx, peer, stream, func(c *outbox.PeerCursor) {
		if c.DivergedAt.IsZero() {
			c.AckedSeq, c.LastSent, c.LastError = max(c.AckedSeq, acked), at, ""
			c.Sent(sent)
			c.ResetRequestedAt, c.ResetForced = time.Time{}, false
		}
	})
}

func (o outboxStore) FailCursor(ctx context.Context, peer, stream string, acked int64, message string) error {
	return o.changeCursor(ctx, peer, stream, func(c *outbox.PeerCursor) {
		if c.DivergedAt.IsZero() && c.AckedSeq <= acked {
			c.LastError = kernel.StoredErrorText(message)
		}
	})
}

func (o outboxStore) MarkCursorDiverged(ctx context.Context, peer, stream string, at time.Time, message string, position outbox.StreamPosition) (bool, error) {
	first := false
	err := o.changeCursor(ctx, peer, stream, func(c *outbox.PeerCursor) {
		if c.DivergedAt.IsZero() {
			c.DivergedAt, c.LastError, c.NoticePending = at, kernel.StoredErrorText(message), true
			c.NoticeStreamID, c.NoticeSeq = position.StreamID, position.Seq
			first = true
		}
	})
	return first, err
}

func (o outboxStore) ConfirmDivergenceNotice(ctx context.Context, peer, stream string, at time.Time) error {
	return o.changeExistingCursor(ctx, peer, stream, func(c *outbox.PeerCursor) {
		if c.DivergedAt.Equal(at) {
			c.NoticePending = false
		}
	})
}

func (o outboxStore) CancelCursorReset(ctx context.Context, peer, stream string, requested time.Time) error {
	return o.changeExistingCursor(ctx, peer, stream, func(c *outbox.PeerCursor) {
		if c.ResetRequestedAt.Equal(requested) {
			c.ResetRequestedAt, c.ResetForced, c.ResetCheckpoint = time.Time{}, false, outbox.StreamPosition{}
		}
	})
}

func (o outboxStore) changeExistingCursor(ctx context.Context, peer, stream string, change func(*outbox.PeerCursor)) error {
	return o.s.Do(ctx, func() error {
		key := peersPair{peer, stream}
		if c, ok := o.cursors().Get(key); ok {
			change(&c)
			o.cursors().Put(key, c)
		}
		return nil
	})
}

func (o outboxStore) BindSnapshotReceipt(ctx context.Context, peer, stream string, at outbox.StreamPosition) error {
	return o.changeExistingCursor(ctx, peer, stream, func(c *outbox.PeerCursor) { c.ResetCheckpoint = at })
}

func (o outboxStore) AcknowledgeSnapshot(ctx context.Context, peer, stream string, at outbox.StreamPosition, now time.Time) (bool, error) {
	ok := false
	err := o.changeExistingCursor(ctx, peer, stream, func(c *outbox.PeerCursor) {
		if at.Receipt != "" && c.ResetCheckpoint == at && !c.ResetRequestedAt.IsZero() {
			c.AckedSeq, c.LastSent = at.Seq, now
			c.ResetRequestedAt, c.DivergedAt, c.ResetForced = time.Time{}, time.Time{}, false
			c.LastError, c.NoticePending, c.ResetCheckpoint = "", false, outbox.StreamPosition{}
			ok = true
		}
	})
	return ok, err
}

func (o outboxStore) RequestCursorReset(ctx context.Context, peer, stream string, at time.Time, forced bool) error {
	return o.changeCursor(ctx, peer, stream, func(c *outbox.PeerCursor) {
		c.ResetRequestedAt, c.ResetCheckpoint, c.ResetForced = at, outbox.StreamPosition{}, forced
	})
}

func (o outboxStore) Cursor(ctx context.Context, peer, stream string) (outbox.PeerCursor, error) {
	var out outbox.PeerCursor
	err := o.s.Do(ctx, func() error {
		var ok bool
		if out, ok = o.cursors().Get(peersPair{peer, stream}); !ok {
			return memtx.NotFound("peer cursor", peer+" "+stream)
		}
		return nil
	})
	return out, err
}

func (o outboxStore) Cursors(ctx context.Context, peer string) ([]outbox.PeerCursor, error) {
	var out []outbox.PeerCursor
	err := o.s.Do(ctx, func() error {
		out = o.cursors().All(func(k peersPair, _ outbox.PeerCursor) bool {
			return peer == "" || k.a == peer
		}, func(a, b outbox.PeerCursor) int {
			return cmp.Or(
				strings.Compare(a.PeerInstanceID, b.PeerInstanceID),
				strings.Compare(a.Stream, b.Stream),
			)
		})
		return nil
	})
	return out, err
}

func (o outboxStore) DeleteCursors(ctx context.Context, peer string) error {
	return o.s.Do(ctx, func() error {
		o.cursors().DeleteWhere(func(k peersPair, c outbox.PeerCursor) bool { return k.a == peer && c.DivergedAt.IsZero() })
		return nil
	})
}

func (o outboxStore) DeleteCursor(ctx context.Context, peer, stream string) error {
	return o.s.Do(ctx, func() error {
		o.cursors().DeleteWhere(func(k peersPair, c outbox.PeerCursor) bool {
			return k == (peersPair{peer, stream}) && c.DivergedAt.IsZero()
		})
		return nil
	})
}

func (o outboxStore) Applied(
	ctx context.Context,
	origin, stream string,
) (outbox.AppliedMarker, error) {
	out := outbox.AppliedMarker{Origin: origin, Stream: stream}
	err := o.s.Do(ctx, func() error {
		if m, ok := o.applied().Get(peersPair{origin, stream}); ok {
			out = m
		}
		return nil
	})
	return out, err
}

// LockApplied is Applied: the store's one gate already serialises every
// transaction.
func (o outboxStore) LockApplied(
	ctx context.Context,
	origin, stream string,
) (outbox.AppliedMarker, error) {
	return o.Applied(ctx, origin, stream)
}

func (o outboxStore) SetApplied(ctx context.Context, m outbox.AppliedMarker) error {
	return o.s.Do(ctx, func() error {
		k := peersPair{m.Origin, m.Stream}
		current, _ := o.applied().Get(k)
		m.DivergedAt, m.DivergedMessage = current.DivergedAt, current.DivergedMessage
		o.applied().Put(k, m)
		return nil
	})
}

func (o outboxStore) MarkAppliedDiverged(ctx context.Context, origin, stream string, at time.Time, message string) error {
	return o.s.Do(ctx, func() error {
		key := peersPair{origin, stream}
		m, _ := o.applied().Get(key)
		if m.DivergedAt.IsZero() {
			m.Origin, m.Stream = origin, stream
			m.DivergedAt, m.DivergedMessage = at, kernel.StoredErrorText(message)
			o.applied().Put(key, m)
		}
		return nil
	})
}

func (o outboxStore) ClearAppliedDiverged(ctx context.Context, origin, stream string) error {
	return o.s.Do(ctx, func() error {
		key := peersPair{origin, stream}
		if m, ok := o.applied().Get(key); ok {
			m.DivergedAt, m.DivergedMessage = time.Time{}, ""
			o.applied().Put(key, m)
		}
		return nil
	})
}

func (o outboxStore) RecordFailedFetch(
	ctx context.Context,
	f outbox.FailedBlobFetch,
) (outbox.FailedBlobFetch, error) {
	f.LastError = kernel.StoredErrorText(f.LastError)
	var out outbox.FailedBlobFetch
	err := o.s.Do(ctx, func() error {
		k := peersPair{f.Stream, f.SHA256}
		cur, ok := o.failed().Get(k)
		if ok {
			cur.Failures++
			cur.LastError = f.LastError
		} else {
			cur = f
			cur.Failures = 1
		}
		o.failed().Put(k, cur)
		out, _ = o.failed().Get(k)
		return nil
	})
	return out, err
}

func (o outboxStore) FailedFetches(
	ctx context.Context,
	stream string,
) ([]outbox.FailedBlobFetch, error) {
	var out []outbox.FailedBlobFetch
	err := o.s.Do(ctx, func() error {
		out = o.failed().All(func(k peersPair, _ outbox.FailedBlobFetch) bool {
			return stream == "" || k.a == stream
		}, func(a, b outbox.FailedBlobFetch) int {
			return cmp.Or(strings.Compare(a.Stream, b.Stream), strings.Compare(a.SHA256, b.SHA256))
		})
		return nil
	})
	return out, err
}

func (o outboxStore) RetryFailedFetch(ctx context.Context, stream, sha256, reason string) error {
	return o.s.Do(ctx, func() error {
		k := peersPair{stream, sha256}
		cur, ok := o.failed().Get(k)
		if !ok {
			return memtx.NotFound("failed blob fetch", stream+" "+sha256)
		}
		cur.Failures++
		cur.LastError = kernel.StoredErrorText(reason)
		o.failed().Put(k, cur)
		return nil
	})
}

func (o outboxStore) FailedFetchPage(ctx context.Context, stream string, limit, offset int) ([]outbox.FailedBlobFetch, bool, error) {
	if limit < 1 || offset < 0 {
		return nil, false, fmt.Errorf("invalid failed fetch page: %w", kernel.ErrInvalid)
	}
	var out []outbox.FailedBlobFetch
	var more bool
	err := o.s.Do(ctx, func() error {
		rows := o.failed().Sorted(func(k peersPair, _ outbox.FailedBlobFetch) bool {
			return stream == "" || k.a == stream
		}, func(a, b outbox.FailedBlobFetch) int {
			return cmp.Or(strings.Compare(a.Stream, b.Stream), strings.Compare(a.SHA256, b.SHA256))
		})
		if offset >= len(rows) {
			return nil
		}
		end := offset + min(limit, len(rows)-offset)
		out, more = kernel.Clone(rows[offset:end]), end < len(rows)
		return nil
	})
	return out, more, err
}

func (o outboxStore) ResetFailedFetch(ctx context.Context, stream, sha256 string) error {
	return o.s.Do(ctx, func() error {
		k := peersPair{stream, sha256}
		cur, ok := o.failed().Get(k)
		if !ok {
			return memtx.NotFound("failed blob fetch", stream+" "+sha256)
		}
		cur.Failures, cur.LastError = 0, ""
		o.failed().Put(k, cur)
		return nil
	})
}

func (o outboxStore) ClearFailedFetch(ctx context.Context, stream, sha256 string) error {
	return o.s.Do(ctx, func() error {
		if !o.failed().Del(peersPair{stream, sha256}) {
			return memtx.NotFound("failed blob fetch", stream+" "+sha256)
		}
		return nil
	})
}

func (o outboxStore) ClearFailedFetches(ctx context.Context, stream string) error {
	if stream == "" {
		return fmt.Errorf("failed fetch stream is required: %w", kernel.ErrInvalid)
	}
	return o.s.Do(ctx, func() error {
		o.failed().DeleteWhere(func(k peersPair, _ outbox.FailedBlobFetch) bool { return k.a == stream })
		return nil
	})
}
