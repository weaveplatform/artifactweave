package distfed_test

import (
	"testing"
	"time"

	streamsync "github.com/weaveplatform/artifactweave/internal/federation/core/sync"
	releasesapi "github.com/weaveplatform/artifactweave/internal/releases/api"
)

// cancelled waits for the abort acknowledgement, holding back the edge's
// reverse dispatch while the source prunes its own entries (#2477).
func cancelled(t *testing.T) (*world, *node, *node, string) {
	t.Helper()
	w, src, edge := cluster(t)
	ctx := t.Context()
	stream := src.open(1004, edge, releasesapi.PriorityMedium)
	src.appendEntry(stream, releasesapi.EntryManifest, releasesapi.ManifestEntry{V: 1})
	if err := src.engine.Dispatch(ctx, edge.id, stream); err != nil {
		t.Fatal(err)
	}
	if _, acked := must2(src.transport.Progress(ctx, stream)); acked != 1 {
		t.Fatalf("manifest acknowledged through %d", acked)
	}
	if err := src.transport.Cancel(ctx, stream); err != nil {
		t.Fatal(err)
	}
	// Separate the last push from cancellation so expiry must use the former.
	w.advance(time.Minute)
	if err := src.engine.Dispatch(ctx, edge.id, stream); err != nil {
		t.Fatal(err)
	}
	if _, acked := must2(src.transport.Progress(ctx, stream)); acked != 2 {
		t.Fatalf("abort acknowledged through %d", acked)
	}
	if err := src.engine.Prune(ctx); err != nil {
		t.Fatal(err)
	}
	if held := must(src.store.Outbox().Read(ctx, src.id, stream, 0, 1)); len(held) != 0 {
		t.Fatal("source still holds outbound entries")
	}
	pending := must(edge.store.Outbox().Read(ctx, edge.id, stream, 0, 2))
	if len(pending) != 1 || pending[0].EventType != releasesapi.EntryStatus || len(src.sink.all()) != 0 {
		t.Fatal("expected one undelivered status on the edge")
	}
	if len(src.jobs()) != 1 {
		t.Fatal("source lost the stream before retirement")
	}
	return w, src, edge, stream
}

func checkCancelledCleanup(t *testing.T, stream string, src, edge *node) {
	t.Helper()
	for _, n := range []*node{src, edge} {
		if len(n.jobs()) != 0 || len(must(n.store.Outbox().Cursors(t.Context(), ""))) != 0 {
			t.Fatal("cancelled stream or cursor survived cleanup")
		}
	}
	if edge.applier.keeps(src.id, stream) {
		t.Fatal("cancelled job's receipt survived cleanup")
	}
	forgotten(t, stream, src, edge)
}

func TestUnitDistributionCancelStatus(t *testing.T) {
	for _, tc := range []struct {
		name        string
		retireFirst bool
	}{
		{"status before retirement", false},
		{"retirement before status", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, src, edge, stream := cancelled(t)
			ctx := t.Context()
			if tc.retireFirst {
				if err := src.kind.Retire(ctx); err != nil {
					t.Fatal(err)
				}
			}
			caller := must(src.store.Peers().Get(ctx, edge.id))
			if !must(src.kind.AllowsStream(ctx, stream, caller, streamsync.Receive)) {
				t.Errorf("abort acknowledged and pruned, edge status queued: source registrations=%d, status refused", len(src.jobs()))
			}
			if err := edge.engine.Dispatch(ctx, src.id, stream); err != nil {
				t.Fatal(err)
			}
			got := src.sink.all()
			if len(got) != 1 || got[0].stream != stream || got[0].edge != edge.id ||
				got[0].status.Status != releasesapi.StatusFailed || got[0].status.GeneralError != releasesapi.GeneralAborted {
				t.Fatalf("after status dispatch: source sink=%+v, edge retains receipt=%t", got, edge.applier.keeps(src.id, stream))
			}
			w.tidy(t)
			checkCancelledCleanup(t, stream, src, edge)
		})
	}
}

func TestUnitDistributionCancelStatusLost(t *testing.T) {
	w, src, edge, stream := cancelled(t)
	w.advance(2*retention - time.Microsecond)
	w.tidy(t)
	if len(src.jobs()) != 1 {
		t.Fatal("source forgot the cancelled stream before twice the idle bound since the last push")
	}
	w.advance(time.Microsecond)
	w.tidy(t)
	if got := src.sink.all(); len(got) != 0 {
		t.Fatalf("a cancelled job received a second outcome on expiry: %+v", got)
	}
	checkCancelledCleanup(t, stream, src, edge)
}

func TestUnitDistributionCloseWithoutStatus(t *testing.T) {
	w, src, edge := cluster(t)
	ctx := t.Context()
	stream := src.open(1, edge, releasesapi.PriorityMedium)
	src.appendEntry(stream, releasesapi.EntryManifest, releasesapi.ManifestEntry{V: 1})
	if err := src.engine.Dispatch(ctx, edge.id, stream); err != nil {
		t.Fatal(err)
	}
	if err := src.transport.Close(ctx, stream); err != nil {
		t.Fatal(err)
	}
	w.tidy(t)
	if len(src.jobs()) != 0 {
		t.Fatal("an explicit close waited for the cancelled job's status window")
	}
}
