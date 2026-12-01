package sync_test

import (
	"context"
	"errors"
	"testing"
	"time"

	streamsync "github.com/weaveplatform/artifactweave/internal/federation/core/sync"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
)

// TestUnitPagesServedRecordTheSequenceSent: a page a pulling peer reads
// raises its cursor's SentSeq to the page's last entry, and its next pull
// acknowledges what it applied; an earlier page never lowers it.
func TestUnitPagesServedRecordTheSequenceSent(t *testing.T) {
	_, a, b := pushed(t)
	for range 5 {
		a.put("k", "v")
	}
	if _, err := a.engine.Events(t.Context(), a.record(b.id), stream, 1, 2); err != nil {
		t.Fatal(err)
	}
	c := must(a.store.Outbox().Cursor(t.Context(), b.id, stream))
	if c.SentSeq != 3 || c.Of(3) != outbox.DeliverySent || c.Of(4) != outbox.DeliveryQueued {
		t.Fatalf("after a page: %+v", c)
	}
	if _, err := a.engine.Events(t.Context(), a.record(b.id), stream, 1, 1); err != nil {
		t.Fatal(err)
	}
	if c := must(a.store.Outbox().Cursor(t.Context(), b.id, stream)); c.SentSeq != 3 {
		t.Errorf("an earlier page lowered SentSeq: %+v", c)
	}
}

// TestUnitBacklogReadsTheCursor reads a peer's backlog as the monitoring
// reads use it: the cursor, the head, the oldest entry not acknowledged
// and its lag, a gap once that entry is pruned, and the delivery error.
func TestUnitBacklogReadsTheCursor(t *testing.T) {
	_, a, b := pushed(t)
	ctx := t.Context()
	none := must(streamsync.ReadBacklog(ctx, a.store.Outbox(), a.id, "no-peer", stream))
	if none.Queued() != 0 || none.Cursor.PeerInstanceID != "no-peer" || none.Lag(time.Now()) != 0 || none.Failed() {
		t.Errorf("no cursor yet, nothing appended: %+v", none)
	}
	first := a.put("k", "1")
	a.put("k", "2")
	got := must(streamsync.ReadBacklog(ctx, a.store.Outbox(), a.id, b.id, stream))
	if got.Head != 2 || got.Queued() != 2 || got.Oldest.Seq != first.Seq || got.Gap {
		t.Fatalf("two queued: %+v", got)
	}
	if lag := got.Lag(first.Created.Add(time.Second)); lag != time.Second {
		t.Errorf("lag %v", lag)
	}
	if lag := got.Lag(first.Created.Add(-time.Second)); lag != 0 {
		t.Errorf("lag before the entry was made: %v", lag)
	}
	if _, err := a.store.Outbox().Prune(ctx, a.id, stream, 1); err != nil {
		t.Fatal(err)
	}
	if err := a.store.Outbox().PutCursor(ctx, outbox.PeerCursor{PeerInstanceID: b.id, Stream: stream, LastError: "refused"}); err != nil {
		t.Fatal(err)
	}
	got = must(streamsync.ReadBacklog(ctx, a.store.Outbox(), a.id, b.id, stream))
	if !got.Gap || got.Oldest.Seq != 2 || !got.Failed() {
		t.Errorf("behind the pruned floor: %+v", got)
	}

	boom := errors.New("boom")
	for name, ob := range map[string]outbox.OutboxStore{
		"cursor": failing{OutboxStore: a.store.Outbox(), cursor: boom},
		"head":   failing{OutboxStore: a.store.Outbox(), head: boom},
		"read":   failing{OutboxStore: a.store.Outbox(), read: boom},
	} {
		if _, err := streamsync.ReadBacklog(ctx, ob, a.id, b.id, stream); !errors.Is(err, boom) {
			t.Errorf("%s failure: %v", name, err)
		}
	}
}

// failing fails one of the outbox reads a backlog makes.
type failing struct {
	outbox.OutboxStore
	cursor, head, read error
}

func (f failing) Cursor(ctx context.Context, peer, s string) (outbox.PeerCursor, error) {
	if f.cursor != nil {
		return outbox.PeerCursor{}, f.cursor
	}
	c, err := f.OutboxStore.Cursor(ctx, peer, s)
	if errors.Is(err, kernel.ErrNotFound) {
		return outbox.PeerCursor{PeerInstanceID: peer, Stream: s}, nil
	}
	return c, err //nolint:wrapcheck // the fake passes the store's own
}

func (f failing) LastSeq(ctx context.Context, origin, s string) (int64, error) {
	if f.head != nil {
		return 0, f.head
	}
	return f.OutboxStore.LastSeq(ctx, origin, s) //nolint:wrapcheck // the fake passes the store's own
}

func (f failing) Read(ctx context.Context, origin, s string, after int64, limit int) ([]outbox.OutboxEntry, error) {
	if f.read != nil {
		return nil, f.read
	}
	return f.OutboxStore.Read(ctx, origin, s, after, limit) //nolint:wrapcheck // the fake passes the store's own
}
