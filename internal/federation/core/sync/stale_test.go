package sync_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	streamsync "github.com/weaveplatform/artifactweave/internal/federation/core/sync"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	retentionapi "github.com/weaveplatform/artifactweave/internal/retention/api"
)

// recoverPeer is the operator's full sync on a, run to its end by b.
func recoverPeer(t *testing.T, a, b *node) {
	t.Helper()
	authorizeReset(t, a, b)
	if r := resyncPeer(t, a, b, false); r.Status != retentionapi.RunCompleted {
		t.Fatalf("full sync: %+v", r)
	}
	assertReset(t, a, b)
}

// The order of #2810, with no timing: the poll is sent with the position
// the receiver holds before the recovery, the whole recovery runs while it
// is on its way, and only then does the sender judge it.
func TestUnitStalePollKeepsRecovery(t *testing.T) {
	w, a, b := restoredPair(t)
	ctx := t.Context()
	pair(t, a, b, fed, model.DeliveryPulled, model.DeliveryPull)
	var d *streamsync.DivergedError
	if err := b.engine.PullFrom(ctx, a.id, stream); !errors.As(err, &d) {
		t.Fatalf("pull before the reset: %v", err)
	}
	old := must(b.store.Outbox().Applied(ctx, a.id, stream)).Position()
	var recovered outbox.PeerCursor
	w.onPull = func(int64) {
		w.onPull = nil
		recoverPeer(t, a, b)
		recovered = must(a.store.Outbox().Cursor(ctx, b.id, stream))
	}
	if err := b.engine.PullFrom(ctx, a.id, stream); err != nil {
		t.Fatalf("poll overtaken by the recovery: %v", err)
	}
	if recovered.PeerInstanceID == "" {
		t.Fatal("the recovery did not run while the poll was in flight")
	}
	if got := must(a.store.Outbox().Cursor(ctx, b.id, stream)); got != recovered {
		t.Fatalf("stale poll changed the recovered cursor: %+v, want %+v", got, recovered)
	}
	if m := must(b.store.Outbox().Applied(ctx, a.id, stream)); !m.DivergedAt.IsZero() || m.Position() == old {
		t.Fatalf("stale answer changed the adopted marker: %+v", m)
	}
	if n := len(b.runs()); n != 1 {
		t.Fatalf("stale answer started a full sync: %d runs, want the recovery's one", n)
	}

	// The same request again, straight to the sender: a second copy of it
	// is refused and changes as little.
	if _, err := a.engine.Events(ctx, a.record(b.id), stream, old, 10); !errors.Is(err, streamsync.ErrGone) {
		t.Fatalf("late poll with the replaced position: %v, want it refused without divergence", err)
	}
	if got := must(a.store.Outbox().Cursor(ctx, b.id, stream)); got != recovered {
		t.Fatalf("late poll changed the recovered cursor: %+v, want %+v", got, recovered)
	}
	if flags := a.resyncs(); len(flags) != 0 {
		t.Fatalf("late poll flagged the peer for a full sync: %+v", flags)
	}

	// The poll the receiver queued in its place carries the adopted
	// position and is served, as is everything after it.
	b.run(streamsync.PullKind)
	a.put("later", "after the stale poll")
	// A second poll acknowledges what the first one delivered.
	for range 2 {
		if err := b.engine.PullFrom(ctx, a.id, stream); err != nil {
			t.Fatalf("poll with the adopted position: %v", err)
		}
	}
	if got := b.state(a).Items["later"].Value; got != "after the stale poll" {
		t.Fatalf("delivery did not resume: %q", got)
	}
	assertReset(t, a, b)
}

// A receiver put back to the very position a recovery replaced reports
// what a stale request reports. It must still end diverged on both sides,
// and stay so.
func TestUnitReceiverRestoredToReplacedPositionDiverges(t *testing.T) {
	for _, pull := range []bool{false, true} {
		t.Run(map[bool]string{false: "push", true: "pull"}[pull], func(t *testing.T) {
			w, a, b := restoredPair(t)
			ctx := t.Context()
			if pull {
				pair(t, a, b, fed, model.DeliveryPulled, model.DeliveryPull)
			}
			old := must(b.store.Outbox().Applied(ctx, a.id, stream))
			authorizeReset(t, a, b)
			b = restorePoint(t, w, b, func(txctx context.Context) error {
				if _, err := b.engine.FullSync(txctx, a.id, stream, false); err != nil {
					return err
				}
				return b.engine.Resync(txctx, a.id, stream)
			})
			c := must(a.store.Outbox().Cursor(ctx, b.id, stream))
			m := must(b.store.Outbox().Applied(ctx, a.id, stream))
			h := must(a.store.Outbox().Head(ctx, a.id, stream))
			if !c.DivergedAt.IsZero() || !c.ResetRequestedAt.IsZero() || c.AckedSeq != h.LastSeq || h.StreamID == old.StreamID ||
				m.Position() != old.Position() || !m.DivergedAt.IsZero() {
				t.Fatalf("want a recovered sender and a receiver back at %+v: cursor %+v, marker %+v, head %+v", old.Position(), c, m, h)
			}

			if pull {
				// The poll alone settles nothing: it sends the receiver
				// to the snapshot, which judges it.
				if err := b.engine.PullFrom(ctx, a.id, stream); err != nil {
					t.Fatalf("poll from the replaced position: %v", err)
				}
				b.run(streamsync.FullSyncKind)
				runs := b.runs()
				if len(runs) != 1 || runs[0].Status != retentionapi.RunFailed || len(b.resyncs()) != 0 {
					t.Fatalf("refused snapshot: runs %+v, flags %+v", runs, b.resyncs())
				}
			} else if err := a.engine.Dispatch(ctx, b.id, stream); err != nil {
				t.Fatal(err)
			}
			c = must(a.store.Outbox().Cursor(ctx, b.id, stream))
			m = must(b.store.Outbox().Applied(ctx, a.id, stream))
			if c.DivergedAt.IsZero() || !strings.Contains(c.LastError, "the peer holds entry 4") ||
				m.DivergedAt.IsZero() || !strings.Contains(m.DivergedMessage, "which the peer does not hold") || m.Position() != old.Position() {
				t.Fatalf("both sides must record divergence: cursor %+v, marker %+v", c, m)
			}

			// Nothing but an operator's reset ends it.
			var d *streamsync.DivergedError
			if pull {
				if err := b.engine.PullFrom(ctx, a.id, stream); !errors.As(err, &d) {
					t.Fatalf("poll after the divergence was recorded: %v", err)
				}
			} else {
				a.put("held", "until an operator acts")
				a.run(streamsync.SendKind)
			}
			if got := must(a.store.Outbox().Cursor(ctx, b.id, stream)); got != c {
				t.Fatalf("diverged cursor changed: %+v, want %+v", got, c)
			}
			if got := must(b.store.Outbox().Applied(ctx, a.id, stream)); got != m {
				t.Fatalf("diverged marker changed: %+v, want %+v", got, m)
			}
			if _, ok := b.state(a).Items["held"]; ok {
				t.Fatal("the sender delivered to a diverged receiver")
			}
		})
	}
}

// The push direction of #2810: the receiver answers a push from the
// position it holds, the recovery runs while that answer is on its way, and
// the sender then reads an answer the recovery has overtaken.
func TestUnitStalePushAnswerKeepsRecovery(t *testing.T) {
	w, a, b := restoredPair(t)
	ctx := t.Context()
	recovered := false
	w.faults.afterPush = func() {
		recoverPeer(t, a, b)
		recovered = true
	}
	if err := a.engine.Dispatch(ctx, b.id, stream); err != nil {
		t.Fatal(err)
	}
	if !recovered {
		t.Fatal("the recovery did not run while the answer was in flight")
	}
	assertReset(t, a, b)

	// The push queued in its place is answered from the adopted position.
	a.run(streamsync.SendKind)
	assertReset(t, a, b)
	a.put("later", "after the stale answer")
	a.run(streamsync.SendKind)
	if got := b.state(a).Items["later"].Value; got != "after the stale answer" {
		t.Fatalf("delivery did not resume: %q", got)
	}
	assertReset(t, a, b)
}

// A receiver that probes is in the same place as one that polls: the
// answer to a probe the recovery overtook starts no second full sync.
func TestUnitStaleProbeStartsNoFullSync(t *testing.T) {
	w, a, b := restoredPair(t)
	w.onPull = func(int64) {
		w.onPull = nil
		recoverPeer(t, a, b)
	}
	if err := b.engine.Resync(t.Context(), a.id, stream); err != nil {
		t.Fatal(err)
	}
	if n := len(b.runs()); w.onPull != nil || n != 1 {
		t.Fatalf("probe overtaken by the recovery: %d runs, want the recovery's one", n)
	}
	assertReset(t, a, b)
}

// A 410 is acted on only once the receiver has read its position again, and
// the sender marks only once it has read the cursor again: a failed read is
// neither a position that moved nor a recovery, and must reach the queue.
func TestUnitStaleAnswerCheckFailuresSurface(t *testing.T) {
	t.Run("pull", func(t *testing.T) {
		w, a, b := restoredPair(t)
		ctx := t.Context()
		pair(t, a, b, fed, model.DeliveryPulled, model.DeliveryPull)
		var d *streamsync.DivergedError
		if err := b.engine.PullFrom(ctx, a.id, stream); !errors.As(err, &d) {
			t.Fatalf("pull before the reset: %v", err)
		}
		authorizeReset(t, a, b)
		// The first read is the position the poll carries.
		w.inject.arm("Outbox.Applied", 1)
		err := b.engine.PullFrom(ctx, a.id, stream)
		w.inject.arm("", 0)
		if !errors.Is(err, errBoom) || len(b.runs()) != 0 {
			t.Fatalf("poll answered 410 with the position unreadable: %v, runs %+v", err, b.runs())
		}
	})
	t.Run("probe", func(t *testing.T) {
		w, a, b := restoredPair(t)
		observeDivergence(t, a, b)
		authorizeReset(t, a, b)
		w.inject.arm("Outbox.Applied", 1)
		err := b.engine.Resync(t.Context(), a.id, stream)
		w.inject.arm("", 0)
		if !errors.Is(err, errBoom) || len(b.runs()) != 0 {
			t.Fatalf("probe answered 410 with the position unreadable: %v, runs %+v", err, b.runs())
		}
	})
	t.Run("push", func(t *testing.T) {
		w, a, b := restoredPair(t)
		ctx := t.Context()
		// The first read prepares the push.
		w.inject.arm("Outbox.Cursor", 1)
		err := a.engine.Dispatch(ctx, b.id, stream)
		w.inject.arm("", 0)
		if !errors.Is(err, errBoom) {
			t.Fatalf("push answered from a foreign position with the cursor unreadable: %v", err)
		}
		if c := must(a.store.Outbox().Cursor(ctx, b.id, stream)); !c.DivergedAt.IsZero() {
			t.Fatalf("divergence recorded without the cursor: %+v", c)
		}
		observeDivergence(t, a, b)
	})
}
