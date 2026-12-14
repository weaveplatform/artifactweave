package sync_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	streamsync "github.com/weaveplatform/artifactweave/internal/federation/core/sync"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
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

func TestUnitPruneDuringSuccessfulPush(t *testing.T) {
	w, a, b := pushed(t)
	ctx := t.Context()
	a.put("base", "acknowledged")
	a.run(streamsync.SendKind)
	a.put("in-flight", "received")
	w.faults.afterPush = func() {
		*a.clock = a.clock.Add(streamsync.DefaultRetention + time.Minute)
		*b.clock = *a.clock
		a.put("next", "still retained")
		if err := a.engine.Prune(ctx); err != nil {
			t.Fatal(err)
		}
		if entries := must(a.store.Outbox().Read(ctx, a.id, stream, 0, 3)); len(entries) != 1 || entries[0].Seq != 3 {
			t.Fatalf("unexpected retained entries: %+v", entries)
		}
	}
	if err := a.engine.Dispatch(ctx, b.id, stream); err != nil {
		t.Fatal(err)
	}
	if c := must(a.store.Outbox().Cursor(ctx, b.id, stream)); !c.DivergedAt.IsZero() || c.AckedSeq != 3 || len(a.resyncs()) != 0 {
		t.Fatalf("pruning invalidated an acknowledged in-flight entry: %+v", c)
	}
	converged(t, b, a)
}

type wrongAcknowledgement struct {
	streamsync.Remote
	field string
}

func (r wrongAcknowledgement) Push(ctx context.Context, p model.Peer, b streamsync.Batch) (outbox.StreamPosition, error) {
	at, err := r.Remote.Push(ctx, p, b)
	if err == nil {
		switch r.field {
		case "entry":
			at.ID = outbox.NewID()
		case "stream":
			at.StreamID = outbox.NewID()
		case "short":
			at = outbox.StreamPosition{}
		}
	}
	return at, err //nolint:wrapcheck // pass through the real refusal
}

func TestUnitSuccessfulPushMustMatchBatch(t *testing.T) {
	for _, field := range []string{"entry", "stream", "short"} {
		t.Run(field, func(t *testing.T) {
			_, a, b := pushed(t)
			a.engine.Remote = wrongAcknowledgement{a.engine.Remote, field}
			a.put("one", "not acknowledged")
			if err := a.engine.Dispatch(t.Context(), b.id, stream); err != nil {
				t.Fatal(err)
			}
			if c := must(a.store.Outbox().Cursor(t.Context(), b.id, stream)); c.DivergedAt.IsZero() || c.AckedSeq != 0 {
				t.Fatalf("invalid successful reply moved cursor: %+v", c)
			}
		})
	}
}

func TestUnitPrunedAcknowledgementOnConflict(t *testing.T) {
	for _, path := range []string{"dispatch", "notify", "notify_success"} {
		t.Run(path, func(t *testing.T) {
			w, a, b := pushed(t)
			ctx := t.Context()
			a.put("base", "acknowledged")
			a.run(streamsync.SendKind)
			a.put("two", "answer lost")
			if path != "notify_success" {
				a.put("three", "answer lost")
			}
			w.faults.dropAnswer = 1
			if err := a.engine.Dispatch(ctx, b.id, stream); !errors.Is(err, errDropped) {
				t.Fatalf("first push: %v, want a lost answer", err)
			}
			if path == "notify_success" {
				a.put("three", "not sent yet")
			}
			if path != "dispatch" {
				if n := must(a.store.Outbox().Prune(ctx, a.id, stream, 2)); n != 2 {
					t.Fatalf("pruned %d entries, want 2", n)
				}
			}
			// Entry three is in the sent batch and matches the peer's reply,
			// but is gone before the sender sees whether it was accepted.
			w.faults.afterPush = func() {
				a.put("next", "still retained")
				if n := must(a.store.Outbox().Prune(ctx, a.id, stream, 3)); n == 0 {
					t.Fatal("no entries pruned while the push was in flight")
				}
			}
			if err := a.engine.Dispatch(ctx, b.id, stream); err != nil {
				t.Fatal(err)
			}
			c := must(a.store.Outbox().Cursor(ctx, b.id, stream))
			if path == "notify_success" {
				if !c.DivergedAt.IsZero() || c.AckedSeq != 3 || len(a.resyncs()) != 0 {
					t.Fatalf("notification was accepted: %+v", c)
				}
				a.run(streamsync.SendKind)
				converged(t, b, a)
			} else if c.DivergedAt.IsZero() || c.AckedSeq != 1 {
				t.Fatalf("a 409 claimed a pruned entry beyond the acknowledgement: %+v", c)
			}
		})
	}
}

type lockingKind struct {
	streamsync.Kind
	node *node
	err  error
}

func (k *lockingKind) LockDelivery(ctx context.Context, _, _ string, _ streamsync.Direction) error {
	if !k.node.store.InTx(ctx) {
		k.node.t.Fatal("registration check outside transaction")
	}
	return k.err
}

func TestUnitDeliveryRegistrationFailure(t *testing.T) {
	ctx := t.Context()
	w, a, b := pushed(t)
	lock := func(n *node) *lockingKind {
		k := &lockingKind{Kind: n.kind, node: n}
		n.engine.Kinds = &streamsync.Registry{}
		if err := n.engine.Kinds.Register(k); err != nil {
			t.Fatal(err)
		}
		return k
	}
	sender, receiver := lock(a), lock(b)
	a.put("a", "one")
	dispatch := func(want error) {
		t.Helper()
		if err := a.engine.Dispatch(ctx, b.id, stream); !errors.Is(err, want) {
			t.Fatalf("dispatch: %v, want %v", err, want)
		}
	}
	sender.err = streamsync.ErrNoStream
	dispatch(nil)
	if w.pushes != 0 {
		t.Fatal("pushed after retirement")
	}
	sender.err = errBoom
	dispatch(errBoom)
	if _, err := a.engine.Events(ctx, a.record(b.id), stream, outbox.StreamPosition{}, 1); !errors.Is(err, errBoom) {
		t.Fatalf("pull: %v", err)
	}
	sender.err, receiver.err = nil, errBoom
	dispatch(errBoom)
	wantApplied(t, b.applied(a), nil)
	if c := must(a.store.Outbox().Cursor(ctx, b.id, stream)); c.AckedSeq != 0 || c.LastError == "" {
		t.Fatal("failed active delivery did not record failure")
	}

	// The receiver commits before the sender loses its registration read.
	// A retry must recover the acknowledgement without reapplying the entry.
	receiver.err = nil
	w.faults.afterPush = func() { sender.err = errBoom }
	dispatch(errBoom)
	if a.cursor(b) != 0 {
		t.Fatal("acknowledged after a failed registration read")
	}
	sender.err = nil
	dispatch(nil)
	wantApplied(t, b.applied(a), seqs(1, 1))
	if c := must(a.store.Outbox().Cursor(ctx, b.id, stream)); c.AckedSeq != 1 || c.LastError != "" {
		t.Fatal("retry did not settle the active stream")
	}
}
