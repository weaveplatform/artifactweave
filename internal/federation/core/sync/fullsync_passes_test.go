package sync_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	streamsync "github.com/weaveplatform/artifactweave/internal/federation/core/sync"
	"github.com/weaveplatform/artifactweave/internal/federation/core/sync/streamtest"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	retentionapi "github.com/weaveplatform/artifactweave/internal/retention/api"
)

// companionPass is the rule of a kind whose keys below "e/" must follow
// every other key, and be removed last: a repository's evidence.
func companionPass(key string, removed bool) int {
	switch {
	case !strings.HasPrefix(key, "e/"):
		return 1
	case !removed:
		return 2
	default:
		return 3
	}
}

// phased is two paired members, B's kind applying in three passes and
// recording what it applied, with B behind A by every kind of difference:
// keys to write, to remove by a tombstone and, for a forced run, to
// discard, each both below "e/" and outside it.
func phased(t *testing.T) (w *world, a, b *node, trace *[]string) {
	t.Helper()
	w = newWorld()
	a, b = w.add(t), w.add(t)
	pair(t, a, b, fed, model.DeliveryPush, model.DeliveryPush)
	for _, k := range []string{"e/gone", "sub-gone", "same"} {
		a.put(k, "1")
	}
	a.run(streamsync.SendKind)
	w.faults.down[b.id] = true
	a.commit(streamtest.Change{Type: streamtest.Delete, Key: "e/gone"})
	a.commit(streamtest.Change{Type: streamtest.Delete, Key: "sub-gone"})
	for _, k := range []string{"e/new", "sub-new", "a-new"} {
		a.put(k, "2")
	}
	a.run(streamsync.SendKind)
	delete(w.faults.down, b.id)
	later := outbox.HLC{Wall: t0.Add(time.Hour).UnixMilli()}
	for _, k := range []string{"e/only-b", "only-b"} {
		if err := b.kind.Diverge(t.Context(), a.id, stream, k, "b's", later); err != nil {
			t.Fatal(err)
		}
	}
	trace = &[]string{}
	b.kind.Passes, b.kind.Pass = 3, companionPass
	b.kind.Trace = func(op, key string) { *trace = append(*trace, op+" "+key) }
	// Two entries to a page: every pass reads several.
	b.engine.Batch = 2
	return w, a, b, trace
}

// passesOf is the pass each traced apply belongs to.
func passesOf(trace []string) []int {
	out := make([]int, 0, len(trace))
	for _, line := range trace {
		op, key, _ := strings.Cut(line, " ")
		out = append(out, companionPass(key, op == "discard" || strings.HasSuffix(key, "gone")))
	}
	return out
}

// TestUnitFullSyncPasses: a kind that applies in passes has everything of
// an earlier pass applied before anything of a later one, whatever the
// order of the keys, from one snapshot taken once; the run ends as any
// other, and the receiver holds what the sender does.
func TestUnitFullSyncPasses(t *testing.T) {
	w, a, b, trace := phased(t)
	taken := 0
	w.onSnapshot = func(cursor string) {
		if cursor == "" {
			taken++
		}
	}
	run := must(b.engine.FullSync(t.Context(), a.id, stream, true))
	b.run(streamsync.FullSyncKind)
	got := slices.Clone(*trace)
	if passes := passesOf(got); !slices.IsSorted(passes) {
		t.Fatalf("applied %q, in passes %v: a later pass ran before an earlier one ended", got, passes)
	}
	slices.Sort(got)
	want := []string{
		"discard e/only-b", "discard only-b", "reconcile a-new", "reconcile e/gone", "reconcile e/new",
		"reconcile sub-gone", "reconcile sub-new",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("applied %q, want each difference once: %q", got, want)
	}
	if taken != 1 {
		t.Fatalf("the snapshot was taken %d times, want once for all three passes", taken)
	}
	converged(t, b, a)
	done := must(b.store.Federation().FullSync(t.Context(), run.ID))
	if done.Status != retentionapi.RunCompleted || done.Pass != 0 || done.Cursor != "" {
		t.Fatalf("run %+v", done)
	}
}

// TestUnitFullSyncPassesResume: a run stopped in its second pass carries
// on in that pass from the page it had reached, without taking the
// snapshot again.
func TestUnitFullSyncPassesResume(t *testing.T) {
	w, a, b, trace := phased(t)
	taken, pages := 0, 0
	w.onSnapshot = func(cursor string) {
		if cursor == "" {
			taken++
		}
		pages++
		// Six entries, two to a page: the fourth page is the first of the
		// second pass. A is unreachable once it has been served.
		if pages == 4 {
			w.mu.Lock()
			w.faults.down[a.id] = true
			w.mu.Unlock()
		}
	}
	run := must(b.engine.FullSync(t.Context(), a.id, stream, true))
	if err := b.engine.Resync(t.Context(), a.id, stream); err == nil {
		t.Fatal("the interrupted run reported success")
	}
	mid := must(b.store.Federation().FullSync(t.Context(), run.ID))
	if mid.Phase != model.FullSyncSnapshot || mid.Pass != 2 || mid.Cursor == "" || mid.Message == "" {
		t.Fatalf("interrupted run %+v, want its place in the second pass", mid)
	}
	first := len(*trace)
	w.onSnapshot = func(cursor string) {
		if cursor == "" {
			taken++
		}
	}
	delete(w.faults.down, a.id)
	restarted := &streamsync.Engine{
		Store: b.engine.Store, Kinds: b.engine.Kinds, Blobs: b.engine.Blobs, Remote: b.engine.Remote,
		Queue: b.engine.Queue, Batch: b.engine.Batch, Now: b.engine.Now,
	}
	if err := restarted.Resync(t.Context(), a.id, stream); err != nil {
		t.Fatal(err)
	}
	b.run(streamsync.FullSyncKind)
	if taken != 1 {
		t.Fatalf("the snapshot was taken %d times, want once", taken)
	}
	for _, p := range passesOf((*trace)[first:]) {
		if p == 1 {
			t.Fatalf("the resumed run applied %q: the first pass again", (*trace)[first:])
		}
	}
	if passes := passesOf(*trace); !slices.IsSorted(passes) {
		t.Fatalf("applied %q, in passes %v", *trace, passes)
	}
	converged(t, b, a)
	if got := must(b.store.Federation().FullSync(t.Context(), run.ID)); got.Status != retentionapi.RunCompleted || got.Pass != 0 {
		t.Fatalf("run %+v", got)
	}
}

// TestUnitFullSyncPassesNeedTheFirstCursor: a peer of a protocol minor
// that does not offer its snapshot from the start is walked once, in the
// order of the keys, as before passes existed; and a peer that stops
// offering it while passes are owed makes the run start over in one walk,
// since the passes left could not be made.
func TestUnitFullSyncPassesNeedTheFirstCursor(t *testing.T) {
	t.Run("never offered", func(t *testing.T) {
		w, a, b, trace := phased(t)
		w.noFirstCursor = true
		run := must(b.engine.FullSync(t.Context(), a.id, stream, true))
		b.run(streamsync.FullSyncKind)
		if len(*trace) != 7 || slices.IsSorted(passesOf(*trace)) {
			t.Fatalf("applied %q: want every difference, in one walk by key", *trace)
		}
		converged(t, b, a)
		if got := must(b.store.Federation().FullSync(t.Context(), run.ID)); got.Status != retentionapi.RunCompleted || got.Pass != 0 {
			t.Fatalf("run %+v", got)
		}
		if w.snapshots != 3 {
			t.Fatalf("%d snapshot pages were read, want the three of one walk", w.snapshots)
		}
	})
	t.Run("withdrawn", func(t *testing.T) {
		w, a, b, _ := phased(t)
		taken := 0
		w.onSnapshot = func(cursor string) {
			if cursor == "" {
				taken++
				return
			}
			// The remote reads the flag once the page is served, so this
			// page, the second of the first pass, is the first without.
			w.mu.Lock()
			w.noFirstCursor = true
			w.mu.Unlock()
		}
		run := must(b.engine.FullSync(t.Context(), a.id, stream, true))
		b.run(streamsync.FullSyncKind)
		if taken != 2 {
			t.Fatalf("the snapshot was taken %d times, want a second for the walk that replaced the passes", taken)
		}
		converged(t, b, a)
		if got := must(b.store.Federation().FullSync(t.Context(), run.ID)); got.Status != retentionapi.RunCompleted || got.Pass != 0 {
			t.Fatalf("run %+v", got)
		}
	})
}

// TestUnitFullSyncPassesOfOnePass: a kind that names one pass, or none, is
// walked once even when the peer offers its first cursor.
func TestUnitFullSyncPassesOfOnePass(t *testing.T) {
	for _, passes := range []int{0, 1} {
		t.Run(fmt.Sprint(passes), func(t *testing.T) {
			w, a, b, trace := phased(t)
			b.kind.Passes = passes
			must(b.engine.FullSync(t.Context(), a.id, stream, true))
			b.run(streamsync.FullSyncKind)
			if len(*trace) != 7 || w.snapshots != 3 {
				t.Fatalf("applied %q over %d pages, want one walk of three", *trace, w.snapshots)
			}
			converged(t, b, a)
		})
	}
}
