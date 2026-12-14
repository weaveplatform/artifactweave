package sync_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	streamsync "github.com/weaveplatform/artifactweave/internal/federation/core/sync"
	"github.com/weaveplatform/artifactweave/internal/federation/core/sync/streamtest"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	retentionapi "github.com/weaveplatform/artifactweave/internal/retention/api"
)

// A delivery backing off after a failure is retried at once by recovery,
// from the acknowledged cursor, so nothing applies twice; a plain recovery
// leaves a healthy peer alone, and a forced one sends to it too.
func TestUnitRecoverRetriesFailedDelivery(t *testing.T) {
	w, a, b := pushed(t)
	a.put("k", "1")
	a.run(streamsync.SendKind)
	w.faults.down[b.id] = true
	a.put("k", "2")
	if err := a.engine.Dispatch(t.Context(), b.id, stream); err == nil {
		t.Fatal("dispatch to a peer that is down succeeded")
	}
	if c := must(a.store.Outbox().Cursor(t.Context(), b.id, stream)); c.LastError == "" || c.AckedSeq != 1 {
		t.Fatalf("cursor %+v, want 1 with the failure", c)
	}
	delete(w.faults.down, b.id)

	if err := a.engine.QueueRecovery(t.Context(), stream, false); err != nil {
		t.Fatal(err)
	}
	a.run(streamsync.RecoverKind)
	wantApplied(t, b.applied(a), seqs(1, 2))
	if c := must(a.store.Outbox().Cursor(t.Context(), b.id, stream)); c.LastError != "" || c.AckedSeq != 2 {
		t.Fatalf("cursor %+v, want 2 and no failure", c)
	}

	// Nothing failed since: a plain recovery sends nothing, a forced one
	// sends what is waiting.
	pushes := w.pushes
	a.put("k", "3")
	if err := a.engine.Recover(t.Context(), stream, false); err != nil {
		t.Fatal(err)
	}
	if w.pushes != pushes {
		t.Fatalf("a plain recovery pushed %d times to a healthy peer", w.pushes-pushes)
	}
	if err := a.engine.Recover(t.Context(), stream, true); err != nil {
		t.Fatal(err)
	}
	wantApplied(t, b.applied(a), seqs(1, 3))

	// A stream of no kind here has nothing to recover.
	if err := a.engine.Recover(t.Context(), "none:x", true); err != nil {
		t.Fatal(err)
	}
}

// A forced recovery pulls from a peer this instance pulls from.
func TestUnitRecoverForcedPulls(t *testing.T) {
	w := newWorld()
	a, b := w.add(t), w.add(t)
	// B pulls from A; A records B as pulled.
	pair(t, a, b, fed, model.DeliveryPulled, model.DeliveryPull)
	a.put("k", "1")
	if err := b.engine.Recover(t.Context(), stream, true); err != nil {
		t.Fatal(err)
	}
	wantApplied(t, b.applied(a), seqs(1, 1))
}

// A forced recovery is queued apart from a plain one, so the plain one
// cannot take its force away.
func TestUnitQueueRecoveryKeepsForce(t *testing.T) {
	_, a, _ := pushed(t)
	for _, force := range []bool{true, false} {
		if err := a.engine.QueueRecovery(t.Context(), stream, force); err != nil {
			t.Fatal(err)
		}
	}
	for _, key := range []string{stream, "force " + stream} {
		if _, err := a.store.WorkQueue().Get(t.Context(), streamsync.RecoverKind, key); err != nil {
			t.Fatalf("%s: %v", key, err)
		}
	}
	a.run(streamsync.RecoverKind)
}

// Forgetting a peer drops its cursor and stops the full sync between the
// two, so nothing holds the stream back for it.
func TestUnitForgetPeer(t *testing.T) {
	_, a, b := pushed(t)
	a.put("k", "1")
	a.run(streamsync.SendKind)
	run, err := b.engine.FullSync(t.Context(), a.id, stream, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.engine.Forget(t.Context(), b.id, stream); err != nil {
		t.Fatal(err)
	}
	if _, err := a.store.Outbox().Cursor(t.Context(), b.id, stream); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("cursor after forget: %v, want none", err)
	}
	if err := b.engine.Forget(t.Context(), a.id, stream); err != nil {
		t.Fatal(err)
	}
	if got := b.resyncs(); len(got) != 0 {
		t.Fatalf("flags after forget: %+v, want none", got)
	}
	r := must(b.store.Federation().FullSync(t.Context(), run.ID))
	if r.Status != retentionapi.RunFailed || r.Message == "" {
		t.Fatalf("run after forget: %+v, want stopped with why", r)
	}
	// Forgetting again, or a peer never known, changes nothing.
	if err := a.engine.Forget(t.Context(), b.id, stream); err != nil {
		t.Fatal(err)
	}
}

// Abandon drops the entries no peer was sent and keeps the numbering, so a
// receiver that applied earlier entries finds the gap rather than a
// sequence it already holds; failures surface, and an empty stream is
// nothing to drop.
func TestUnitAbandonDropsHeldEntries(t *testing.T) {
	w, a, b := pushed(t)
	ctx := t.Context()
	w.faults.down[b.id] = true
	a.put("k", "1")
	a.put("k", "2")
	if err := a.engine.Abandon(ctx, stream); err != nil {
		t.Fatal(err)
	}
	if got := must(a.store.Outbox().Read(ctx, a.id, stream, 0, 0)); len(got) != 0 {
		t.Fatalf("entries after Abandon: %+v", got)
	}
	if head := must(a.store.Outbox().LastSeq(ctx, a.id, stream)); head != 2 {
		t.Fatalf("head after Abandon = %d, want 2", head)
	}
	if got := a.put("k", "3"); got.Seq != 3 {
		t.Fatalf("next entry %d, want 3", got.Seq)
	}
	if err := a.engine.Abandon(ctx, "test:empty"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Instance.ID", "Outbox.LastSeq", "Outbox.Prune"} {
		w.inject.arm(name, 0)
		if err := a.engine.Abandon(ctx, stream); !errors.Is(err, errBoom) {
			t.Errorf("Abandon past a failed %s: %v", name, err)
		}
	}
	w.inject.arm("", 0)
}

// A stream of higher priority is queued ahead of the others, so under
// contention its dispatcher runs first.
func TestUnitPriorityDispatchesFirst(t *testing.T) {
	const high = "test:high"
	w, a, b := pushed(t)
	a.kind.Subscribe(high, b.id)
	b.kind.Subscribe(high, a.id)
	a.engine.Priority = func(_ context.Context, s string) int {
		if s == high {
			return 1
		}
		return 0
	}
	a.put("k", "standard")
	if _, err := a.kind.Commit(t.Context(), a.engine, high, streamtest.Change{
		Type: streamtest.Put, Key: "k", Value: "high",
	}, nil); err != nil {
		t.Fatal(err)
	}
	std := must(a.store.WorkQueue().Get(t.Context(), streamsync.SendKind, b.id+" "+stream))
	hi := must(a.store.WorkQueue().Get(t.Context(), streamsync.SendKind, b.id+" "+high))
	if lead := std.NotBefore.Sub(hi.NotBefore); lead != streamsync.PriorityLead {
		t.Fatalf("high priority leads by %v, want %v", lead, streamsync.PriorityLead)
	}
	a.run(streamsync.SendKind)
	if i, j := slices.Index(w.pushed, high), slices.Index(w.pushed, stream); i < 0 || j < 0 || i > j {
		t.Fatalf("pushed %v, want %s first", w.pushed, high)
	}
}

// Pruning runs as often as PruneInterval, or a sixth of a shorter
// retention window.
func TestUnitPruneEvery(t *testing.T) {
	for _, c := range []struct {
		retention, want time.Duration
	}{
		{0, streamsync.PruneInterval},
		{time.Minute, 10 * time.Second},
		{time.Second, time.Second},
		{30 * 24 * time.Hour, streamsync.PruneInterval},
	} {
		e := streamsync.Engine{Retention: c.retention}
		if got := e.PruneEvery(); got != c.want {
			t.Errorf("retention %v: every %v, want %v", c.retention, got, c.want)
		}
	}
}

// A store failure in recovery's or forgetting's own reads and writes is
// reported; one in a delivery recovery runs is left to the queue's
// back-off, as any run's is. Once the failure clears, recovery delivers.
func TestUnitRecoverAndForgetFailuresSurface(t *testing.T) {
	for _, name := range []string{
		"Instance.ID", "Peers.Get", "Kind.Subscribers", "Outbox.Cursor", "Outbox.RaiseCursor",
		"Resyncs.Clear", "Outbox.DeleteCursor",
	} {
		for skip := range 3 {
			t.Run(fmt.Sprintf("%s-%d", name, skip), func(t *testing.T) {
				w, a, b := pushed(t)
				w.faults.down[b.id] = true
				a.put("k", "1")
				_ = a.engine.Dispatch(t.Context(), b.id, stream)
				delete(w.faults.down, b.id)
				if _, err := b.engine.FullSync(t.Context(), a.id, stream, false); err != nil {
					t.Fatal(err)
				}
				w.inject.arm(name, skip)
				errs := []error{
					a.engine.Recover(t.Context(), stream, true),
					b.engine.Forget(t.Context(), a.id, stream),
					a.engine.Forget(t.Context(), b.id, stream),
				}
				own := skip == 0 && name != "Outbox.RaiseCursor"
				if own && w.inject.hit() > 0 && !slices.ContainsFunc(errs, func(err error) bool { return errors.Is(err, errBoom) }) {
					t.Fatalf("%s failed %d calls and nothing reported it: %v", name, w.inject.hit(), errs)
				}
				w.inject.arm("", 0)
				if err := b.engine.Forget(t.Context(), a.id, stream); err != nil {
					t.Fatal(err)
				}
				if err := a.engine.Recover(t.Context(), stream, true); err != nil {
					t.Fatal(err)
				}
				wantApplied(t, b.applied(a), seqs(1, 1))
			})
		}
	}
}

// TestUnitRequestedFullSyncKeepsTheFlagARacingPushStartedBefore runs a
// requested full sync (a sender's fullSync asking B to resync, FED-04)
// while A's push to B is in flight: B flags itself when the request
// arrives, then its run takes A's snapshot, which flags B on A at the
// position the push started from. B refuses the push as busy, so the push
// clears neither flag (unflagCaughtUp), and the run, not the push, brings
// B to the snapshot; A's pushes then resume after it.
func TestUnitRequestedFullSyncKeepsTheFlagARacingPushStartedBefore(t *testing.T) {
	w := newWorld()
	a, b := w.add(t), w.add(t)
	pair(t, a, b, fed, model.DeliveryPush, model.DeliveryPush)
	for i := range 3 {
		a.put(fmt.Sprint("k", i), "first")
	}
	a.run(streamsync.SendKind)
	for i := range 3 {
		a.put(fmt.Sprint("k", i), "second")
	}
	from := a.cursor(b)
	w.mu.Lock()
	w.faults.beforePush = func() {
		if _, err := b.engine.FullSync(t.Context(), a.id, stream, true); err != nil {
			t.Error(err)
			return
		}
		// The run's first snapshot page, as B's FullSyncKind fetches it.
		p, err := b.store.Peers().Get(t.Context(), a.id)
		if err != nil {
			t.Error(err)
			return
		}
		if _, err := (remote{w: w, from: b}).Snapshot(t.Context(), p, stream, "", outbox.StreamPosition{}, streamsync.MaxBatch); err != nil {
			t.Error(err)
		}
	}
	w.mu.Unlock()
	a.run(streamsync.SendKind)
	if f := a.resyncs(); len(f) != 1 || f[0].Receiver != b.id || f[0].Position != from {
		t.Fatalf("A's flags %+v after the push, want B's at %d", f, from)
	}
	if len(b.resyncs()) != 1 {
		t.Fatalf("B's flags %+v, want its run's", b.resyncs())
	}
	b.run(streamsync.FullSyncKind)
	converged(t, b, a)
	if len(a.resyncs()) != 0 || len(b.resyncs()) != 0 {
		t.Fatalf("flags A %+v B %+v after the run", a.resyncs(), b.resyncs())
	}
	a.put("after", "the run")
	a.run(streamsync.SendKind)
	converged(t, b, a)
}

func TestUnitPullAndRemovalLockCursorBeforeResync(t *testing.T) {
	w, a, b := pushed(t)
	ctx := t.Context()
	pair(t, a, b, fed, model.DeliveryPulled, model.DeliveryPull)
	a.put("one", "retained on removal")
	if err := b.engine.PullFrom(ctx, a.id, stream); err != nil {
		t.Fatal(err)
	}
	checkOrder := func(cursor string) {
		t.Helper()
		trace := w.inject.trace
		if i, j := slices.Index(trace, cursor), slices.Index(trace, "Resyncs.Clear"); i < 0 || j <= i {
			t.Fatalf("expected %s before Resyncs.Clear, got %v", cursor, trace)
		}
	}
	w.inject.trace = []string{}
	if err := b.engine.PullFrom(ctx, a.id, stream); err != nil {
		t.Fatal(err)
	}
	checkOrder("Outbox.Cursor")
	if a.cursor(b) != 1 {
		t.Fatal("pull did not acknowledge the entry")
	}
	must(a.engine.Snapshot(ctx, a.record(b.id), stream, "", a.position(1), 1))
	a.kind.Subscribe(stream)
	w.inject.trace = []string{}
	if err := a.store.Tx(ctx, func(ctx context.Context) error { return a.engine.Forget(ctx, b.id, stream) }); err != nil {
		t.Fatal(err)
	}
	checkOrder("Outbox.DeleteCursor")
	if len(a.resyncs()) != 0 || len(must(a.store.Outbox().Cursors(ctx, b.id))) != 0 || len(b.applied(a)) != 1 {
		t.Fatal("removal should clear the cursor and snapshot flag while retaining the receiver position")
	}
}
