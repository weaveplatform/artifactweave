package sync_test

import (
	"errors"
	"fmt"
	"testing"

	streamsync "github.com/weaveplatform/artifactweave/internal/federation/core/sync"
)

// snapshotWhilePushing arms the next push of a's stream to B so that,
// before B sees it, A appends entries 2 to 5 and B takes a full sync of
// A's stream and catches up: B then expects 6 of a push A built when its
// head was 1, and A's cursor for B already stands at 5 from the catch-up
// pull. after runs last, inside the same window.
func snapshotWhilePushing(t *testing.T, w *world, a, b *node, after func()) {
	t.Helper()
	a.put("k", "1")
	w.faults.beforePush = func() {
		for i := 2; i <= 5; i++ {
			a.put("k", fmt.Sprint(i))
		}
		if _, err := b.engine.FullSync(t.Context(), a.id, stream, false); err != nil {
			t.Error(err)
		}
		b.run(streamsync.FullSyncKind)
		if got := a.cursor(b); got != 5 {
			t.Errorf("A's cursor for B after the catch-up pull = %d, want 5", got)
		}
		if after != nil {
			after()
		}
	}
}

// TestUnitPushFromStaleHeadAfterSnapshotResumes: a push built before more
// entries were appended reaches the receiver after it took a snapshot of
// them, and is refused with 409 past the head the push read. The sender
// reads its head again and resumes from the receiver's position, rather
// than reporting the receiver ahead of the outbox on the cursor (#2122).
func TestUnitPushFromStaleHeadAfterSnapshotResumes(t *testing.T) {
	w, a, b := pushed(t)
	snapshotWhilePushing(t, w, a, b, nil)
	if err := a.engine.Dispatch(t.Context(), b.id, stream); err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	c := must(a.store.Outbox().Cursor(t.Context(), b.id, stream))
	if c.AckedSeq != 5 || c.LastError != "" {
		t.Fatalf("cursor %+v, want 5 and no failure", c)
	}
	converged(t, b, a)

	// The stream goes on from there.
	a.put("k", "6")
	a.run(streamsync.SendKind)
	converged(t, b, a)
	if got := a.cursor(b); got != 6 {
		t.Fatalf("cursor %d, want 6", got)
	}
}

// TestUnitPushFailureKeepsAnAcknowledgementMadeMeanwhile: a push that
// fails after the receiver acknowledged past its start, through a full
// sync's catch-up pull, leaves that acknowledgement standing and records
// no failure on it, so Grid monitoring does not report the entries it
// covers as failed while the receiver stays unreachable (#2122).
func TestUnitPushFailureKeepsAnAcknowledgementMadeMeanwhile(t *testing.T) {
	w, a, b := pushed(t)
	snapshotWhilePushing(t, w, a, b, func() { w.faults.down[b.id] = true })
	if err := a.engine.Dispatch(t.Context(), b.id, stream); err == nil {
		t.Fatal("a push to an unreachable peer succeeded")
	}
	c := must(a.store.Outbox().Cursor(t.Context(), b.id, stream))
	if c.AckedSeq != 5 || c.LastError != "" {
		t.Fatalf("cursor %+v, want 5 and no failure", c)
	}

	// A failure at the position the peer holds is still recorded.
	a.put("k", "6")
	err := a.engine.Dispatch(t.Context(), b.id, stream)
	c = must(a.store.Outbox().Cursor(t.Context(), b.id, stream))
	if err == nil || c.AckedSeq != 5 || c.LastError == "" {
		t.Fatalf("dispatch %v, cursor %+v: want 5 with the failure", err, c)
	}
	delete(w.faults.down, b.id)
	a.run(streamsync.SendKind)
	converged(t, b, a)
	if c := must(a.store.Outbox().Cursor(t.Context(), b.id, stream)); c.AckedSeq != 6 || c.LastError != "" {
		t.Fatalf("cursor %+v, want 6 and no failure", c)
	}
}

// TestUnitPushRereadFailuresSurface: a store failure while the head or
// the cursor is read again after the push surfaces for the queue to retry,
// and leaves the cursor as the catch-up pull stored it.
func TestUnitPushRereadFailuresSurface(t *testing.T) {
	for _, tc := range []struct {
		name string
		down bool
	}{{"Outbox.Head", false}, {"Outbox.FailCursor", true}} {
		t.Run(tc.name, func(t *testing.T) {
			w, a, b := pushed(t)
			snapshotWhilePushing(t, w, a, b, func() {
				w.faults.down[b.id] = tc.down
				w.inject.arm(tc.name, 0)
			})
			if err := a.engine.Dispatch(t.Context(), b.id, stream); !errors.Is(err, errBoom) {
				t.Fatalf("dispatch: %v, want the store failure", err)
			}
			w.inject.arm("", 0)
			c := must(a.store.Outbox().Cursor(t.Context(), b.id, stream))
			if c.AckedSeq != 5 || c.LastError != "" {
				t.Fatalf("cursor %+v, want 5 and no failure", c)
			}
		})
	}
}
