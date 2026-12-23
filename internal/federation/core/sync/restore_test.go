package sync_test

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/federation/core/federated"
	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	streamsync "github.com/weaveplatform/artifactweave/internal/federation/core/sync"
	"github.com/weaveplatform/artifactweave/internal/federation/core/sync/streamtest"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	retentionapi "github.com/weaveplatform/artifactweave/internal/retention/api"
)

// memtx copies every table and sequence when a transaction starts and puts
// the copy back on rollback. Only the backed-up instance participates, so
// restoring it preserves everything its peer has already committed.
func restorePoint(t *testing.T, w *world, n *node, sinceBackup func(context.Context) error) *node {
	t.Helper()
	rewind := errors.New("restore the saved database")
	err := n.store.Tx(t.Context(), func(ctx context.Context) error {
		if err := sinceBackup(ctx); err != nil {
			return err
		}
		return rewind
	})
	if !errors.Is(err, rewind) {
		t.Fatal(err)
	}
	restarted := w.start(t, n.store, n.blobs)
	subs := must(n.kind.Subscribers(t.Context(), stream))
	restarted.kind.Subscribe(stream, subs...)
	return restarted
}

func TestUnitRestoredSenderIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name        string
		writes      int
		pull        bool
		failedPush  bool
		downAtStart bool
	}{
		{name: "push_head_below", writes: 1},
		{name: "push_head_past", writes: 4},
		{name: "push_head_past_after_failed_push", writes: 4, failedPush: true},
		{name: "pull_head_below", writes: 1, pull: true},
		{name: "pull_head_past", writes: 4, pull: true},
		{name: "quiet_member"},
		{name: "quiet_member_peer_down_at_start", downAtStart: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, a, b := pushed(t)
			a.put("baseline", "both hold this")
			a.run(streamsync.SendKind)
			a = restorePoint(t, w, a, func(ctx context.Context) error {
				for i := range 3 {
					_, err := a.kind.Commit(ctx, a.engine, stream, streamtest.Change{
						Type: streamtest.Put, Key: fmt.Sprintf("old-%d", i), Value: "before restore",
					}, nil)
					if err != nil {
						return err
					}
				}
				return a.engine.Dispatch(ctx, b.id, stream)
			})
			ctx := t.Context()
			wantApplied(t, b.applied(a), seqs(1, 4))
			if got := must(a.store.Outbox().LastSeq(ctx, a.id, stream)); got != 1 {
				t.Fatalf("restored head %d, want 1", got)
			}
			if tc.pull {
				pair(t, a, b, fed, model.DeliveryPulled, model.DeliveryPull)
			}
			for i := range tc.writes {
				a.put(fmt.Sprintf("new-%d", i), "after restore")
			}
			if tc.failedPush {
				w.faults.down[b.id] = true
				if err := a.engine.Dispatch(ctx, b.id, stream); err == nil {
					t.Fatal("expected a failed push while the peer was offline")
				}
				c := must(a.store.Outbox().Cursor(ctx, b.id, stream))
				if c.SentSeq <= 4 {
					t.Fatalf("sent sequence %d, want past the receiver's position 4", c.SentSeq)
				}
				delete(w.faults.down, b.id)
			}
			if tc.downAtStart {
				w.faults.down[b.id] = true
				if err := a.engine.Sweep(ctx); err != nil {
					t.Fatal(err)
				}
				a.run(streamsync.SendKind)
				delete(w.faults.down, b.id)
			}

			var exchangeErr error
			switch {
			case tc.pull:
				exchangeErr = b.engine.PullFrom(ctx, a.id, stream)
			case tc.writes > 0:
				exchangeErr = a.engine.Dispatch(ctx, b.id, stream)
			default:
				if err := a.engine.Sweep(ctx); err != nil {
					t.Fatal(err)
				}
				a.run(streamsync.SendKind)
			}
			c := must(a.store.Outbox().Cursor(ctx, b.id, stream))
			message := fmt.Sprintf(
				"^stream %s has diverged from peer %s: the peer holds entry 4 \\([0-9a-f]{32}\\) of stream id [0-9a-f]{32}, which this instance never sent; run a full sync of the stream$",
				regexp.QuoteMeta(stream),
				regexp.QuoteMeta(b.id),
			)
			if !regexp.MustCompile(message).MatchString(c.LastError) {
				t.Errorf("sender cursor error %q, want the durable divergence message for entry 4 (exchange returned %v)", c.LastError, exchangeErr)
			}
			if c.AckedSeq != 1 {
				t.Errorf("acknowledged sequence %d, want backup's sequence 1", c.AckedSeq)
			}
			wantApplied(t, b.applied(a), seqs(1, 4))
		})
	}
}

// A backup can capture the source after it served the baseline snapshot but
// before the receiver's catch-up pull cleared the source's flag.
func TestUnitQuietRestoredSnapshotSourceChecksPeer(t *testing.T) {
	w, a, b := pushed(t)
	ctx := t.Context()
	a.put("baseline", "snapshot contents")
	caller := a.record(b.id)
	snapshot := must(a.engine.Snapshot(ctx, caller, stream, "", outbox.StreamPosition{}, streamsync.MaxBatch))
	a = restorePoint(t, w, a, func(ctx context.Context) error {
		if _, err := a.engine.Events(ctx, caller, stream, outbox.StreamPosition{}, 1); err != nil {
			return err
		}
		if err := a.engine.Dispatch(ctx, b.id, stream); err != nil {
			return err
		}
		if _, err := a.kind.Commit(ctx, a.engine, stream, streamtest.Change{Type: streamtest.Put, Key: "later", Value: "at peer"}, nil); err != nil {
			return err
		}
		return a.engine.Dispatch(ctx, b.id, stream)
	})
	if at := must(b.store.Outbox().Applied(ctx, a.id, stream)); at.LastSeq <= snapshot.Sequence {
		t.Fatalf("peer position %d, want past backup snapshot %d", at.LastSeq, snapshot.Sequence)
	}
	if err := a.engine.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	a.run(streamsync.SendKind)
	c := must(a.store.Outbox().Cursor(ctx, b.id, stream))
	m := must(b.store.Outbox().Applied(ctx, a.id, stream))
	if c.DivergedAt.IsZero() || m.DivergedAt.IsZero() || c.AckedSeq != 0 {
		t.Fatalf("quiet snapshot source did not record both sides of the divergence: cursor %+v, marker %+v", c, m)
	}
}

func TestUnitHealthyPeerIsNotRefused(t *testing.T) {
	t.Run("retried_batch", func(t *testing.T) {
		w, a, b := pushed(t)
		a.put("one", "applied once")
		w.faults.dropAnswer = 1
		if err := a.engine.Dispatch(t.Context(), b.id, stream); !errors.Is(err, errDropped) {
			t.Fatalf("first push returned %v, want a lost answer", err)
		}
		a.put("two", "new entry")
		a.run(streamsync.SendKind)
		wantApplied(t, b.applied(a), seqs(1, 2))
		converged(t, b, a)
	})
	t.Run("snapshot_in_flight", func(t *testing.T) {
		w, a, b := pushed(t)
		snapshotWhilePushing(t, w, a, b, nil)
		if err := a.engine.Dispatch(t.Context(), b.id, stream); err != nil {
			t.Fatal(err)
		}
		a.put("after", "delivered")
		a.run(streamsync.SendKind)
		converged(t, b, a)
	})
	for _, prune := range []bool{false, true} {
		name := "readded_member_entry_held"
		if prune {
			name = "readded_member_entry_pruned"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			_, a, b := pushed(t)
			a.put("first", "before removal")
			a.run(streamsync.SendKind)
			a.kind.Subscribe(stream)
			if err := a.engine.Forget(ctx, b.id, stream); err != nil {
				t.Fatal(err)
			}
			if m := must(b.store.Outbox().Applied(ctx, a.id, stream)); m.LastSeq != 1 {
				t.Fatalf("removal left marker %+v, want sequence 1", m)
			}
			a.put("second", "while removed")
			if prune {
				if err := a.engine.Prune(ctx); err != nil {
					t.Fatal(err)
				}
			}
			a.kind.Subscribe(stream, b.id)
			a.put("third", "after rejoining")
			a.run(streamsync.SendKind)
			b.run(streamsync.FullSyncKind)
			converged(t, b, a)
			c := must(a.store.Outbox().Cursor(ctx, b.id, stream))
			if c.LastError != "" || c.AckedSeq != 3 {
				t.Fatalf("cursor after rejoining %+v, want acknowledged sequence 3", c)
			}
		})
	}
	t.Run("receiver_restored", func(t *testing.T) {
		w, a, b := pushed(t)
		ctx := t.Context()
		a.put("first", "both held at backup")
		a.run(streamsync.SendKind)
		pair(t, a, b, fed, model.DeliveryPulled, model.DeliveryPull)
		a.put("second", "after receiver backup")
		b = restorePoint(t, w, b, func(txctx context.Context) error {
			if err := b.engine.PullFrom(txctx, a.id, stream); err != nil {
				return err
			}
			return b.engine.PullFrom(txctx, a.id, stream)
		})
		if a.cursor(b) != 2 || !slices.Equal(b.applied(a), seqs(1, 1)) {
			t.Fatal("expected the sender to have acknowledged entry 2 and the restored receiver to hold only entry 1")
		}
		pair(t, a, b, fed, model.DeliveryPush, model.DeliveryPush)
		a.put("third", "after receiver restore")
		if err := a.engine.Dispatch(ctx, b.id, stream); err != nil {
			t.Fatal(err)
		}
		wantApplied(t, b.applied(a), seqs(1, 3))
		converged(t, b, a)
	})
}

func TestUnitReaddedPeerKeepsRetainedCheckpointBeyondPrunedPrefix(t *testing.T) {
	_, a, b := pushed(t)
	ctx := t.Context()
	first := a.put("old", "pruned after acknowledgement")
	a.run(streamsync.SendKind)
	if n := must(a.store.Outbox().Prune(ctx, a.id, stream, first.Seq)); n != 1 {
		t.Fatal("expected the acknowledged prefix to be pruned")
	}
	a.put("held", "checkpoint retained")
	a.run(streamsync.SendKind)
	a.kind.Subscribe(stream)
	if err := a.engine.Forget(ctx, b.id, stream); err != nil {
		t.Fatal(err)
	}
	a.put("later", "while removed")
	a.kind.Subscribe(stream, b.id)
	a.put("last", "after rejoining")
	a.run(streamsync.SendKind)
	converged(t, b, a)
	if n := len(b.runs()); n != 0 {
		t.Fatalf("retained checkpoint started %d full syncs", n)
	}
}

// restoredPair returns peers that shared entry 1 at backup and entries
// 2-4 before the sender was restored. The receiver still has all four.
func restoredPair(t *testing.T) (*world, *node, *node) {
	t.Helper()
	w, a, b := pushed(t)
	a.put("base", "at backup")
	a.run(streamsync.SendKind)
	a = restorePoint(t, w, a, func(ctx context.Context) error {
		for i := range 3 {
			if _, err := a.kind.Commit(ctx, a.engine, stream, streamtest.Change{Type: streamtest.Put, Key: fmt.Sprint("late-", i), Value: "after backup"}, nil); err != nil {
				return err
			}
		}
		return a.engine.Dispatch(ctx, b.id, stream)
	})
	return w, a, b
}

func authorizeReset(t *testing.T, a, b *node) {
	t.Helper()
	authorizeResetMode(t, a, b, false)
}

func authorizeResetMode(t *testing.T, a, b *node, forced bool) {
	t.Helper()
	*a.clock = a.clock.Add(time.Second)
	if err := a.store.Outbox().RequestCursorReset(t.Context(), b.id, stream, *a.clock, forced); err != nil {
		t.Fatal(err)
	}
}

func resyncPeer(t *testing.T, a, b *node, forced bool) model.FullSyncRun {
	t.Helper()
	if _, err := b.engine.FullSync(t.Context(), a.id, stream, forced); err != nil {
		t.Fatal(err)
	}
	b.run(streamsync.FullSyncKind)
	return b.runs()[0]
}

func observeDivergence(t *testing.T, a, b *node) {
	t.Helper()
	if err := a.engine.Dispatch(t.Context(), b.id, stream); err != nil {
		t.Fatal(err)
	}
	cursor := must(a.store.Outbox().Cursor(t.Context(), b.id, stream))
	m := must(b.store.Outbox().Applied(t.Context(), a.id, stream))
	if cursor.DivergedAt.IsZero() || m.DivergedAt.IsZero() {
		t.Fatalf("both peers should report divergence, cursor %+v, marker %+v", cursor, m)
	}
}

func assertReset(t *testing.T, a, b *node) {
	t.Helper()
	ctx := t.Context()
	c := must(a.store.Outbox().Cursor(ctx, b.id, stream))
	m := must(b.store.Outbox().Applied(ctx, a.id, stream))
	h := must(a.store.Outbox().Head(ctx, a.id, stream))
	if !c.DivergedAt.IsZero() || !c.ResetRequestedAt.IsZero() || c.LastError != "" || c.ResetCheckpoint.Receipt != "" || c.NoticePending ||
		!m.DivergedAt.IsZero() || m.DivergedMessage != "" || m.StreamID != h.StreamID || m.LastSeq != h.LastSeq || m.LastID != h.LastID || c.AckedSeq != h.LastSeq {
		t.Fatalf("after snapshot: sender %+v, receiver %+v, head %+v", c, m, h)
	}
}

func TestUnitResetBeforeDetection(t *testing.T) {
	_, a, b := restoredPair(t)
	old := must(b.store.Outbox().Applied(t.Context(), a.id, stream)).Position()
	authorizeReset(t, a, b)
	r := resyncPeer(t, a, b, false)
	if r.Status != retentionapi.RunCompleted {
		t.Fatalf("full sync: %+v", r)
	}
	assertReset(t, a, b)
	h := must(a.store.Outbox().Head(t.Context(), a.id, stream))
	if h.StreamID == old.StreamID || h.PreviousStreamID != old.StreamID || len(b.state(a).Items) != 4 {
		t.Fatalf("reset of plain repository lost data or failed to renew: head %+v, items %v", h, b.state(a).Items)
	}
	a.put("continued", "after adopting")
	a.run(streamsync.SendKind)
	if b.state(a).Items["continued"].Value != "after adopting" {
		t.Fatal("delivery did not resume")
	}
}

func TestUnitForcedResetDiscards(t *testing.T) {
	_, a, b := restoredPair(t)
	observeDivergence(t, a, b)
	authorizeResetMode(t, a, b, true)
	if r := resyncPeer(t, a, b, true); r.Status != retentionapi.RunCompleted || !r.Forced {
		t.Fatalf("forced run: %+v", r)
	}
	assertReset(t, a, b)
	converged(t, b, a)
}

type authoritativeKind struct{ *streamtest.Kind }

func (authoritativeKind) AuthoritativeSnapshot(context.Context, string) (bool, error) {
	return true, nil
}

func authoritative(t *testing.T, b *node) {
	t.Helper()
	b.engine.Kinds = &streamsync.Registry{}
	if err := b.engine.Kinds.Register(authoritativeKind{b.kind}); err != nil {
		t.Fatal(err)
	}
}

func TestUnitResetOfReceiverDiscards(t *testing.T) {
	_, a, b := restoredPair(t)
	authoritative(t, b)
	observeDivergence(t, a, b)
	authorizeReset(t, a, b)
	if r := resyncPeer(t, a, b, false); r.Status != retentionapi.RunCompleted || !r.Forced {
		t.Fatalf("receiver-mode run: %+v", r)
	}
	assertReset(t, a, b)
	converged(t, b, a)
}

func TestUnitAutomaticResyncDoesNotReset(t *testing.T) {
	_, a, b := restoredPair(t)
	authoritative(t, b)
	before := b.state(a)
	r := resyncPeer(t, a, b, false)
	if r.Status != retentionapi.RunFailed || !strings.Contains(r.Message, "which the peer does not hold") || len(b.resyncs()) != 0 {
		t.Fatalf("automatic resync: %+v, flags %+v", r, b.resyncs())
	}
	if !equalItems(b.state(a).Items, before.Items) {
		t.Fatal("automatic snapshot removed receiver-only data")
	}
}

func TestUnitReaddedDivergedMemberStaysDiverged(t *testing.T) {
	_, a, b := restoredPair(t)
	observeDivergence(t, a, b)
	a.kind.Subscribe(stream)
	if err := a.engine.Forget(t.Context(), b.id, stream); err != nil {
		t.Fatal(err)
	}
	pair(t, a, b, fed, model.DeliveryPush, model.DeliveryPush)
	r := resyncPeer(t, a, b, true)
	if r.Status != retentionapi.RunFailed || len(b.state(a).Items) != 4 {
		t.Fatalf("automatic resync after rejoining: %+v", r)
	}
	c := must(a.store.Outbox().Cursor(t.Context(), b.id, stream))
	if c.DivergedAt.IsZero() {
		t.Fatal("removal erased the divergence record")
	}
}

func TestUnitResetRequestFromBackupIsNotHonoured(t *testing.T) {
	w, a, b := restoredPair(t)
	authoritative(t, b)
	authorizeReset(t, a, b)
	// The restored process starts after the operator's saved request.
	later := a.clock.Add(time.Second)
	restarted := w.startAt(t, a.store, a.blobs, later)
	restarted.kind.Subscribe(stream, b.id)
	if r := resyncPeer(t, restarted, b, false); r.Status != retentionapi.RunFailed {
		t.Fatalf("restart honoured a saved request: %+v", r)
	}
	if c := must(a.store.Outbox().Cursor(t.Context(), b.id, stream)); !c.ResetRequestedAt.IsZero() {
		t.Fatalf("expired request still present: %+v", c)
	}
	if len(b.state(restarted).Items) != 4 {
		t.Fatal("a restored request discarded data")
	}
	m := must(b.store.Outbox().Applied(t.Context(), a.id, stream))
	_, err := restarted.engine.Events(t.Context(), restarted.record(b.id), stream, m.Position(), 1)
	var d *streamsync.DivergedError
	if !errors.As(err, &d) {
		t.Fatalf("pull after restart: %v", err)
	}
}

func TestUnitOrdinarySnapshotCheckpointSurvivesHeadAdvance(t *testing.T) {
	// The peer has acknowledged 6, and the sender prunes through 7 while
	// the peer is away. The head still identifies 7 until the next write.
	gap := func(t *testing.T) (*world, *node, *node) {
		t.Helper()
		w, a, b := pushed(t)
		ctx := t.Context()
		for i := 1; i <= 6; i++ {
			a.put("value", fmt.Sprint(i))
		}
		a.run(streamsync.SendKind)
		pair(t, a, b, fed, model.DeliveryPulled, model.DeliveryPull)
		a.put("value", "expired-7")
		*a.clock = a.clock.Add(streamsync.DefaultRetention + time.Minute)
		*b.clock = *a.clock
		if err := a.engine.Prune(ctx); err != nil {
			t.Fatal(err)
		}
		if a.cursor(b) != 6 || len(must(a.store.Outbox().Read(ctx, a.id, stream, 0, 1))) != 0 {
			t.Fatal("expected an acknowledged 6 and an empty outbox")
		}
		return w, a, b
	}
	t.Run("catch_up", func(t *testing.T) {
		w, a, b := gap(t)
		ctx := t.Context()
		checkpoint := a.position(7)
		if err := b.engine.PullFrom(ctx, a.id, stream); err != nil {
			t.Fatal(err)
		}
		w.onPull = func(seq int64) {
			if seq != 7 {
				t.Fatalf("first catch-up pull after %d, want 7", seq)
			}
			w.onPull = nil
			if got := must(b.store.Outbox().Applied(ctx, a.id, stream)).Position(); got != checkpoint || a.cursor(b) != 6 {
				t.Fatalf("before catch-up: receiver %+v, sender acknowledgement %d", got, a.cursor(b))
			}
			a.put("value", "after-snapshot-8")
		}
		if err := b.engine.Resync(ctx, a.id, stream); err != nil {
			t.Fatalf("first catch-up pull after head advanced: %v", err)
		}
		runs := b.runs()
		if w.onPull != nil || w.snapshots != 1 || len(runs) != 1 || runs[0].Forced || runs[0].SnapshotSeq != 7 ||
			runs[0].Status != retentionapi.RunCompleted || a.cursor(b) != 7 {
			t.Fatalf("runs %+v, snapshots %d, acknowledgement %d", runs, w.snapshots, a.cursor(b))
		}
		wantApplied(t, b.applied(a), append(seqs(1, 6), "8"))
		converged(t, b, a)
		if err := b.engine.PullFrom(ctx, a.id, stream); err != nil {
			t.Fatal(err)
		}
		assertReset(t, a, b)
		t.Log("ordinary snapshot at pruned 7 acknowledged after head advanced to 8, applied 1..6 and 8")
	})
	for _, fault := range []string{"entry_id", "stream_id", "sequence", "wrong_peer", "expired", "already_diverged", "unexpected_receipt"} {
		t.Run(fault, func(t *testing.T) {
			w, a, b := gap(t)
			ctx := t.Context()
			receiver := b
			if fault == "wrong_peer" {
				receiver = w.add(t)
				put(t, a, receiver, fed, model.DeliveryPulled)
				a.kind.Subscribe(stream, b.id, receiver.id)
			}
			from := must(receiver.store.Outbox().Applied(ctx, a.id, stream)).Position()
			page := must(a.engine.Snapshot(ctx, a.record(receiver.id), stream, "", from, 1))
			if page.Receipt != "" || page.Sequence != 7 {
				t.Fatalf("expected ordinary snapshot at 7: %+v", page)
			}
			at := outbox.StreamPosition{StreamID: page.StreamID, Seq: page.Sequence, ID: page.SequenceID}
			a.put("value", "after-snapshot-8")
			switch fault {
			case "entry_id":
				at.ID = outbox.NewID()
			case "stream_id":
				// Both stream ids are valid for delivery. Only one names the snapshot.
				at.StreamID = must(a.store.Outbox().RenewStream(ctx, a.id, stream)).StreamID
			case "sequence":
				at.Seq = 8
				if n := must(a.store.Outbox().Prune(ctx, a.id, stream, 8)); n != 1 {
					t.Fatalf("pruned %d entries, want 1", n)
				}
				a.put("value", "nine")
			case "expired":
				if n := must(a.store.Snapshots().PruneSnapshots(ctx, a.clock.Add(streamsync.SnapshotIdle))); n != 1 {
					t.Fatalf("pruned %d snapshots, want 1", n)
				}
			case "already_diverged":
				other := at
				other.ID = outbox.NewID()
				var d *streamsync.DivergedError
				if _, err := a.engine.Events(ctx, a.record(b.id), stream, other, 1); !errors.As(err, &d) {
					t.Fatalf("expected initial divergence, got %v", err)
				}
			case "unexpected_receipt":
				at.Receipt = outbox.NewID()
			}
			got, err := a.engine.Events(ctx, a.record(b.id), stream, at, 1)
			var d *streamsync.DivergedError
			c := must(a.store.Outbox().Cursor(ctx, b.id, stream))
			if !errors.As(err, &d) || d.At != at || len(got.Entries) != 0 || c.AckedSeq != 6 || c.DivergedAt.IsZero() {
				t.Fatalf("pull: %+v, %v, cursor %+v", got, err, c)
			}
		})
	}
}

func TestUnitPullAfterUnacknowledgedPositionIsPruned(t *testing.T) {
	w, a, b := pushed(t)
	ctx := t.Context()
	for i := 1; i <= 5; i++ {
		a.put("value", fmt.Sprint(i))
	}
	a.run(streamsync.SendKind)
	pair(t, a, b, fed, model.DeliveryPulled, model.DeliveryPull)
	a.put("value", "pulled-6")
	if err := b.engine.PullFrom(ctx, a.id, stream); err != nil {
		t.Fatal(err)
	}
	// B applied 6 but went offline before the next pull acknowledged it.
	before := must(a.store.Outbox().Cursor(ctx, b.id, stream))
	at := must(b.store.Outbox().Applied(ctx, a.id, stream)).Position()
	if before.LastSent.IsZero() || before.AckedSeq != 5 || before.SentSeq != 6 || at.Seq != 6 {
		t.Fatalf("before pruning: cursor %+v, position %+v", before, at)
	}
	a.put("value", "expired-7")
	*a.clock = a.clock.Add(streamsync.DefaultRetention + time.Minute)
	*b.clock = *a.clock
	if err := a.engine.Prune(ctx); err != nil {
		t.Fatal(err)
	}
	if entries := must(a.store.Outbox().Read(ctx, a.id, stream, 0, 1)); len(entries) != 0 {
		t.Fatalf("entries still held after pruning: %+v", entries)
	}
	checkPaused := func() {
		t.Helper()
		err := b.engine.PullFrom(ctx, a.id, stream)
		var d *streamsync.DivergedError
		if !errors.As(err, &d) || d.At != at {
			t.Fatalf("pull returned %v, want DIVERGED at %+v", err, at)
		}
		c := must(a.store.Outbox().Cursor(ctx, b.id, stream))
		m := must(b.store.Outbox().Applied(ctx, a.id, stream))
		if c.DivergedAt.IsZero() || m.DivergedAt.IsZero() || c.AckedSeq != before.AckedSeq || m.Position() != at ||
			len(b.runs()) != 0 || w.snapshots != 0 || b.state(a).Items["value"].Value != "pulled-6" {
			t.Fatalf("pruned pull changed state or started a snapshot: cursor %+v, marker %+v", c, m)
		}
		wantApplied(t, b.applied(a), seqs(1, 6))
		t.Logf("DIVERGED: sender acknowledgement unchanged at %d, receiver applied position unchanged at %d, snapshots %d", c.AckedSeq, m.LastSeq, w.snapshots)
	}
	checkPaused()
	a.put("value", "retained-8")
	checkPaused()

	authorizeReset(t, a, b)
	if err := b.engine.PullFrom(ctx, a.id, stream); err != nil {
		t.Fatal(err)
	}
	b.run(streamsync.FullSyncKind)
	assertReset(t, a, b)
	converged(t, b, a)
}

func TestUnitResetReachesUnreachablePuller(t *testing.T) {
	w, a, b := restoredPair(t)
	ctx := t.Context()
	pair(t, a, b, fed, model.DeliveryPulled, model.DeliveryPull)
	w.faults.down[b.id] = true
	err := b.engine.PullFrom(ctx, a.id, stream)
	var d *streamsync.DivergedError
	if !errors.As(err, &d) {
		t.Fatalf("pull before reset: %v", err)
	}
	authorizeReset(t, a, b)
	b.run(streamsync.SweepKind)
	b.run(streamsync.PullKind)
	b.run(streamsync.FullSyncKind)
	assertReset(t, a, b)
	if len(b.runs()) != 1 || b.runs()[0].Status != retentionapi.RunCompleted {
		t.Fatalf("puller's runs: %+v", b.runs())
	}
}

func TestUnitReceiverRefusesForeignEntry(t *testing.T) {
	for _, pull := range []bool{false, true} {
		t.Run(map[bool]string{false: "push", true: "pull"}[pull], func(t *testing.T) {
			_, a, b := restoredPair(t)
			ctx := t.Context()
			m := must(b.store.Outbox().Applied(ctx, a.id, stream))
			for i := range 4 {
				a.put(fmt.Sprint("restored-", i), "new history")
			}
			var err error
			if pull {
				pair(t, a, b, fed, model.DeliveryPulled, model.DeliveryPull)
				err = b.engine.PullFrom(ctx, a.id, stream)
			} else {
				h := must(a.store.Outbox().Head(ctx, a.id, stream))
				entries := must(a.store.Outbox().Read(ctx, a.id, stream, m.LastSeq, 1))
				_, err = b.engine.Receive(
					ctx,
					b.record(a.id),
					streamsync.Batch{Origin: a.id, Stream: stream, StreamID: h.StreamID, PreviousID: entries[0].PrevID, FromSeq: m.Expect(), Entries: entries},
				)
			}
			var d *streamsync.DivergedError
			next := must(b.store.Outbox().Applied(ctx, a.id, stream))
			want := fmt.Sprintf(
				"stream %s from peer %s has diverged: this instance applied entry %d (%s) of stream id %s, which the peer does not hold; run a full sync of the stream",
				stream,
				a.id,
				m.LastSeq,
				m.LastID,
				m.StreamID,
			)
			if !errors.As(err, &d) || d.At != m.Position() || next.Position() != m.Position() || next.DivergedAt.IsZero() || next.DivergedMessage != want {
				t.Fatalf("reply %v, marker %+v; want %q at %+v", err, next, want, m.Position())
			}
			wantApplied(t, b.applied(a), seqs(1, 4))
		})
	}
}

func TestUnitDivergedCursorStays(t *testing.T) {
	w, a, b := restoredPair(t)
	ctx := t.Context()
	w.faults.afterPush = func() { w.faults.down[b.id] = true }
	if err := a.engine.Dispatch(ctx, b.id, stream); err != nil {
		t.Fatal(err)
	}
	first := must(a.store.Outbox().Cursor(ctx, b.id, stream))
	if !first.NoticePending || first.DivergedAt.IsZero() {
		t.Fatalf("disconnect lost notice: %+v", first)
	}
	delete(w.faults.down, b.id)
	if err := a.engine.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	a.run(streamsync.SendKind)
	c := must(a.store.Outbox().Cursor(ctx, b.id, stream))
	if c.NoticePending || must(b.store.Outbox().Applied(ctx, a.id, stream)).DivergedAt.IsZero() {
		t.Fatalf("notice was not confirmed: %+v", c)
	}
	before := w.pushes
	a.put("delayed", "hold until reset")
	if err := a.engine.Recover(ctx, stream, true); err != nil {
		t.Fatal(err)
	}
	a.run(streamsync.SendKind)
	if w.pushes != before {
		t.Fatal("sender pushed to a diverged peer after notice confirmation")
	}
	stale := a.position(1)
	_, err := a.engine.Events(ctx, a.record(b.id), stream, stale, 1)
	var d *streamsync.DivergedError
	if !errors.As(err, &d) {
		t.Fatalf("old matching pull: %v", err)
	}
	if c != must(a.store.Outbox().Cursor(ctx, b.id, stream)) {
		t.Fatal("old matching pull changed the diverged cursor")
	}
	authorizeReset(t, a, b)
	m := must(b.store.Outbox().Applied(ctx, a.id, stream))
	page := must(a.engine.Snapshot(ctx, a.record(b.id), stream, "", m.Position(), streamsync.MaxBatch))
	at := outbox.StreamPosition{StreamID: page.StreamID, Seq: page.Sequence, ID: page.SequenceID}
	_, err = a.engine.Events(ctx, a.record(b.id), stream, at, 1)
	if !errors.Is(err, streamsync.ErrGone) || must(a.store.Outbox().Cursor(ctx, b.id, stream)).DivergedAt.IsZero() {
		t.Fatalf("snapshot position without its receipt: %v", err)
	}
	if page.Receipt == "" {
		t.Fatal("authorized snapshot lacks receipt")
	}
	r := resyncPeer(t, a, b, false)
	if r.Status != retentionapi.RunCompleted {
		t.Fatalf("resync: %+v", r)
	}
	assertReset(t, a, b)
	wantApplied(t, b.applied(a), seqs(1, 4))
}

func TestUnitResetReceiptSurvivesCheckpointPruning(t *testing.T) {
	w, a, b := restoredPair(t)
	observeDivergence(t, a, b)
	checkpoint := a.put("snapshot", "included")
	authorizeReset(t, a, b)
	snapshots := 0
	w.onSnapshot = func(cursor string) {
		if cursor == "" {
			snapshots++
		}
	}
	pruned := false
	w.onPull = func(seq int64) {
		if pruned || seq != checkpoint.Seq {
			return
		}
		a.put("later", "after snapshot")
		if n := must(a.store.Outbox().Prune(t.Context(), a.id, stream, seq)); n == 0 {
			t.Fatal("the snapshot checkpoint was not pruned")
		}
		pruned = true
	}
	run := resyncPeer(t, a, b, false)
	if !pruned || snapshots != 1 || run.Status != retentionapi.RunCompleted {
		t.Fatalf("pruned %t, snapshots %d, run %+v", pruned, snapshots, run)
	}
	c := must(a.store.Outbox().Cursor(t.Context(), b.id, stream))
	if c.AckedSeq != checkpoint.Seq || !c.DivergedAt.IsZero() || c.ResetCheckpoint.Receipt != "" {
		t.Fatalf("pruned snapshot checkpoint was not acknowledged: %+v", c)
	}
	if err := a.engine.Dispatch(t.Context(), b.id, stream); err != nil {
		t.Fatal(err)
	}
	assertReset(t, a, b)
}

func TestUnitStaleCursorWriteKeepsDiverged(t *testing.T) {
	_, a, b := restoredPair(t)
	ctx := t.Context()
	ob := a.store.Outbox()
	stale := must(ob.Cursor(ctx, b.id, stream))
	observeDivergence(t, a, b)
	before := must(ob.Cursor(ctx, b.id, stream))
	if err := ob.MoveCursor(ctx, b.id, stream, stale.AckedSeq+3, t0); err != nil {
		t.Fatal(err)
	}
	if err := ob.FailCursor(ctx, b.id, stream, stale.AckedSeq, "connection failed"); err != nil {
		t.Fatal(err)
	}
	if err := ob.RaiseCursor(ctx, b.id, stream, 8, 10, t0); err != nil {
		t.Fatal(err)
	}
	if got := must(ob.Cursor(ctx, b.id, stream)); got != before {
		t.Fatalf("stale writes changed cursor: %+v -> %+v", before, got)
	}
}

func TestUnitCloneIsRefused(t *testing.T) {
	w, a, b := pushed(t)
	ctx := t.Context()
	a.put("base", "both branches")
	a.run(streamsync.SendKind)
	var original streamsync.Batch
	a = restorePoint(t, w, a, func(txctx context.Context) error {
		write := func(key string) (outbox.OutboxEntry, error) {
			return a.kind.Commit(txctx, a.engine, stream, streamtest.Change{Type: streamtest.Put, Key: key, Value: "original"}, nil)
		}
		if _, err := write("one"); err != nil {
			return err
		}
		if err := a.engine.Dispatch(txctx, b.id, stream); err != nil {
			return err
		}
		en, err := write("two")
		if err != nil {
			return err
		}
		h, err := a.store.Outbox().Head(txctx, a.id, stream)
		original = streamsync.Batch{Origin: a.id, Stream: stream, StreamID: h.StreamID, FromSeq: en.Seq, PreviousID: en.PrevID, Entries: []outbox.OutboxEntry{en}}
		return err
	})
	a.put("one", "other history")
	a.put("two", "other history")
	observeDivergence(t, a, b)
	wantApplied(t, b.applied(a), seqs(1, 2))
	if _, err := b.engine.Receive(ctx, b.record(a.id), original); err != nil {
		t.Fatalf("entry following the accepted branch: %v", err)
	}
	if m := must(b.store.Outbox().Applied(ctx, a.id, stream)); m.LastID != original.Entries[0].ID || m.DivergedAt.IsZero() || b.state(a).Items["two"].Value != "original" {
		t.Fatalf("accepted original branch: %+v", m)
	}
}

type nonsnapshotKind struct{ streamsync.Kind }

func TestUnitRestoredDistributionStreamIsRefused(t *testing.T) {
	_, a, b := restoredPair(t)
	for _, n := range []*node{a, b} {
		n.engine.Kinds = &streamsync.Registry{}
		if err := n.engine.Kinds.Register(nonsnapshotKind{n.kind}); err != nil {
			t.Fatal(err)
		}
	}
	observeDivergence(t, a, b)
	c := must(a.store.Outbox().Cursor(t.Context(), b.id, stream))
	m := must(b.store.Outbox().Applied(t.Context(), a.id, stream))
	if !strings.HasSuffix(c.LastError, "; this stream cannot be resynchronised") || !strings.HasSuffix(m.DivergedMessage, "; this stream cannot be resynchronised") {
		t.Fatalf("stream without a reconciler: %+v %+v", c, m)
	}
	if _, err := b.engine.FullSync(t.Context(), a.id, stream, false); !errors.Is(err, streamsync.ErrNoSnapshot) {
		t.Fatalf("full sync: %v", err)
	}
}

func TestUnitResetLeavesHealthyPeerOnStream(t *testing.T) {
	w, a, b := restoredPair(t)
	c := w.add(t)
	pair(t, a, c, fed, model.DeliveryPush, model.DeliveryPush)
	a.kind.Subscribe(stream, b.id, c.id)
	entry := must(a.store.Outbox().Read(t.Context(), a.id, stream, 0, 1))[0]
	caller := c.record(a.id)
	if _, err := c.engine.Receive(
		t.Context(),
		caller,
		streamsync.Batch{Origin: a.id, Stream: stream, StreamID: a.position(1).StreamID, FromSeq: 1, Entries: []outbox.OutboxEntry{entry}},
	); err != nil {
		t.Fatal(err)
	}
	authorizeReset(t, a, b)
	resyncPeer(t, a, b, false)
	pages := w.snapshots
	a.put("later", "healthy and restored")
	a.run(streamsync.SendKind)
	converged(t, c, a)
	m := must(c.store.Outbox().Applied(t.Context(), a.id, stream))
	if m.StreamID != a.position(2).StreamID || !m.DivergedAt.IsZero() || w.snapshots != pages {
		t.Fatalf("healthy receiver after renewal: %+v", m)
	}
}

func TestUnitAuthorizedResetRetiresPriorNoticeIdentity(t *testing.T) {
	_, a, b := pushed(t)
	ctx := t.Context()
	a.put("base", "shared checkpoint")
	a.run(streamsync.SendKind)
	checkpoint := must(b.store.Outbox().Applied(ctx, a.id, stream)).Position()
	since := *a.clock
	store := a.store.Outbox()
	if !must(store.MarkCursorDiverged(ctx, b.id, stream, since, "recorded divergence", checkpoint)) {
		t.Fatal("expected the first divergence record")
	}
	if err := store.ConfirmDivergenceNotice(ctx, b.id, stream, since); err != nil {
		t.Fatal(err)
	}
	authorizeReset(t, a, b)
	if run := resyncPeer(t, a, b, false); run.Status != retentionapi.RunCompleted {
		t.Fatalf("full sync: %+v", run)
	}
	assertReset(t, a, b)
	head := must(store.Head(ctx, a.id, stream))
	if head.StreamID == checkpoint.StreamID || head.PreviousStreamID != checkpoint.StreamID {
		t.Fatal("authorized snapshot reused the previous divergence notice's stream identity")
	}
	if head.LastSeq != checkpoint.Seq || head.LastID != checkpoint.ID {
		t.Fatal("retiring an identity changed the matching snapshot checkpoint")
	}
}

func TestUnitResetAdoptsLaggingDivergedPeer(t *testing.T) {
	w, a, b := pushed(t)
	c := w.add(t)
	pair(t, a, c, fed, model.DeliveryPush, model.DeliveryPush)
	a.kind.Subscribe(stream, b.id, c.id)
	a.put("base", "shared")
	a.run(streamsync.SendKind)
	a = restorePoint(t, w, a, func(ctx context.Context) error {
		change := func(name string) error {
			_, err := a.kind.Commit(ctx, a.engine, stream, streamtest.Change{Type: streamtest.Put, Key: name, Value: "before restore"}, nil)
			return err
		}
		if err := change("second"); err != nil {
			return err
		}
		if err := a.engine.Dispatch(ctx, c.id, stream); err != nil {
			return err
		}
		if err := change("third"); err != nil {
			return err
		}
		return a.engine.Dispatch(ctx, b.id, stream)
	})
	authorizeReset(t, a, b)
	authorizeReset(t, a, c)
	resyncPeer(t, a, b, false)
	id := a.position(1).StreamID
	observeDivergence(t, a, c)
	resyncPeer(t, a, c, false)
	assertReset(t, a, c)
	if next := a.position(1).StreamID; next != id {
		t.Fatalf("second receiver renewed the same stream twice: %s -> %s", id, next)
	}
	if len(c.state(a).Items) != 2 || len(b.state(a).Items) != 3 {
		t.Fatal("plain reset removed receiver-only items")
	}
}

func TestUnitTwoResetsRefuseAbsentPeer(t *testing.T) {
	_, a, b := pushed(t)
	ctx := t.Context()
	a.put("base", "held while away")
	a.run(streamsync.SendKind)
	// Each renewal records exactly one previous identity. A receiver away
	// across both can still name a real retained entry under the older ID.
	original := must(b.store.Outbox().Applied(ctx, a.id, stream))
	first := must(a.store.Outbox().RenewStream(ctx, a.id, stream))
	second := must(a.store.Outbox().RenewStream(ctx, a.id, stream))
	if second.PreviousStreamID != first.StreamID || original.LastID != second.LastID {
		t.Fatal("expected an unchanged entry across two renewals")
	}
	a.put("after", "later")
	observeDivergence(t, a, b)
	authorizeReset(t, a, b)
	resyncPeer(t, a, b, false)
	assertReset(t, a, b)
	converged(t, b, a)
}

type refusedResync struct{ federated.Remote }

func (refusedResync) RequestResync(context.Context, model.Peer, string, bool) error {
	return &federated.RemoteRefusal{Status: 403, Message: "refused"}
}

type resetStore struct{ store }

func (s resetStore) Configs() configdoc.ConfigStore { return s.platform.Configs() }

func TestUnitRefusedResetRequestIsConsumed(t *testing.T) {
	_, a, b := pushed(t)
	ctx := t.Context()
	const repo = "repo:archive"
	member := model.FederationMember{RepoKey: "archive", PeerInstanceID: b.id, BaseURL: "https://b.example", RemoteRepoKey: "archive", Enabled: true}
	if err := a.store.Federation().SetMembers(ctx, "archive", []model.FederationMember{member}); err != nil {
		t.Fatal(err)
	}
	if err := a.store.Outbox().RequestCursorReset(ctx, b.id, repo, t0.Add(time.Second), false); err != nil {
		t.Fatal(err)
	}
	r := federated.Resyncer{Membership: federated.Membership{Store: resetStore{a.store}}, Remote: refusedResync{}}
	if err := r.Send(ctx, work.WorkItem{Key: b.id + "/archive/forced"}); !errors.Is(err, work.ErrPermanent) {
		t.Fatalf("refused request: %v", err)
	}
	if c := must(a.store.Outbox().Cursor(ctx, b.id, repo)); !c.ResetRequestedAt.IsZero() {
		t.Fatalf("refused request still authorized: %+v", c)
	}
}

// sharedItems makes both test peers list their replica of the same
// repository. The ordinary streamtest kind keeps each origin's items
// separately so tests of one-way streams can inspect them independently.
type sharedItems struct {
	*streamtest.Kind
	origin string
}

func (s sharedItems) SnapshotItems(ctx context.Context, _, stream, after string, limit int) ([]model.SnapshotEntry, error) {
	return s.Kind.SnapshotItems(ctx, s.origin, stream, after, limit)
}

func (s sharedItems) LocalItems(ctx context.Context, _, stream, after string, limit int) ([]model.SnapshotEntry, error) {
	return s.Kind.LocalItems(ctx, s.origin, stream, after, limit)
}

func (s sharedItems) Reconcile(ctx context.Context, _, stream string, en model.SnapshotEntry, held bool) error {
	return s.Kind.Reconcile(ctx, s.origin, stream, en, held)
}

func (s sharedItems) Discard(ctx context.Context, _, stream, key string) error {
	return s.Kind.Discard(ctx, s.origin, stream, key)
}

func TestUnitResetEitherOrder(t *testing.T) {
	for _, restoredFirst := range []bool{false, true} {
		t.Run(map[bool]string{false: "healthy_first", true: "restored_first"}[restoredFirst], func(t *testing.T) {
			_, a, b := restoredPair(t)
			a.put("new", "after restore")
			observeDivergence(t, a, b)
			for _, n := range []*node{a, b} {
				n.engine.Kinds = &streamsync.Registry{}
				if err := n.engine.Kinds.Register(sharedItems{n.kind, a.id}); err != nil {
					t.Fatal(err)
				}
			}
			pairs := [][2]*node{{b, a}, {a, b}}
			if restoredFirst {
				slices.Reverse(pairs)
			}
			for _, pair := range pairs {
				authorizeReset(t, pair[0], pair[1])
				if r := resyncPeer(t, pair[0], pair[1], false); r.Status != retentionapi.RunCompleted {
					t.Fatalf("reconciliation failed: %+v", r)
				}
			}
			got := a.state(a).Items
			if len(got) != 5 || !equalItems(got, b.state(a).Items) {
				t.Fatalf("restored %v, healthy %v; both must hold all five", got, b.state(a).Items)
			}
		})
	}
}

func TestUnitOrdinarySnapshotIgnoresPendingForce(t *testing.T) {
	_, a, b := pushed(t)
	a.put("a", "first page")
	a.put("b", "last page")
	authorizeResetMode(t, a, b, true)
	b.engine.Batch = 1
	if r := resyncPeer(t, a, b, false); r.Forced || r.Status != retentionapi.RunCompleted {
		t.Fatalf("ordinary catch-up picked up reset authority: %+v", r)
	}
	converged(t, b, a)
}

type changedResetMode struct{ streamsync.Remote }

func (r changedResetMode) Snapshot(ctx context.Context, p model.Peer, s, cursor string, at outbox.StreamPosition, limit int) (streamsync.SnapshotPage, error) {
	page, err := r.Remote.Snapshot(ctx, p, s, cursor, at, limit)
	if cursor != "" {
		page.ResetForced = !page.ResetForced
	}
	return page, err //nolint:wrapcheck // simulate a changed mode in an otherwise valid reply
}

func TestUnitResetModeCannotChangeOnContinuation(t *testing.T) {
	_, a, b := restoredPair(t)
	ctx := t.Context()
	a.put("a", "first page")
	observeDivergence(t, a, b)
	authorizeReset(t, a, b)
	b.engine.Batch = 1
	b.engine.Remote = changedResetMode{b.engine.Remote}
	run := must(b.engine.FullSync(ctx, a.id, stream, false))
	if err := b.engine.Resync(ctx, a.id, stream); !errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("changed mode on last page: %v", err)
	}
	mid := must(b.store.Federation().FullSync(ctx, run.ID))
	if mid.Forced || mid.Cursor == "" || len(b.state(a).Items) != 5 {
		t.Fatalf("changed mode applied: %+v, items %v", mid, b.state(a).Items)
	}
}

func TestUnitSupersededSnapshotKeepsNewApproval(t *testing.T) {
	w, a, b := restoredPair(t)
	ctx := t.Context()
	a.put("a", "first page")
	observeDivergence(t, a, b)
	authorizeResetMode(t, a, b, true)
	// The replacement drops the old snapshot. Replaying its cursor must
	// refuse the old request without revoking its successor.
	at := must(b.store.Outbox().Applied(ctx, a.id, stream)).Position()
	old := must(a.engine.Snapshot(ctx, a.record(b.id), stream, "", at, 1))
	if old.NextCursor == "" || old.Receipt == "" || !old.ResetForced {
		t.Fatalf("first reset: %+v", old)
	}
	authorizeReset(t, a, b)
	b.engine.Batch = 1
	var checked bool
	w.onSnapshot = func(cursor string) {
		if cursor == "" {
			return
		}
		current := must(a.store.Outbox().Cursor(ctx, b.id, stream))
		if current.ResetCheckpoint.Receipt == "" || current.ResetCheckpoint.Receipt == old.Receipt || current.ResetForced {
			t.Fatalf("replacement reset: %+v", current)
		}
		_, err := a.engine.Snapshot(ctx, a.record(b.id), stream, old.NextCursor, outbox.StreamPosition{}, 1)
		var d *streamsync.DivergedError
		if !errors.As(err, &d) || d.At != at {
			t.Fatalf("stale continuation: %v", err)
		}
		if got := must(a.store.Outbox().Cursor(ctx, b.id, stream)); got != current {
			t.Fatalf("stale continuation changed the replacement: %+v, want %+v", got, current)
		}
		checked = true
	}
	if r := resyncPeer(t, a, b, false); !checked || r.Forced || r.Status != retentionapi.RunCompleted || len(b.state(a).Items) != 5 {
		t.Fatalf("replacement reset: %+v, checked %v, items %v", r, checked, b.state(a).Items)
	}
	assertReset(t, a, b)
}

func TestUnitInterruptedForcedResetRequiresNewApproval(t *testing.T) {
	for _, cause := range []string{"sender_restart", "snapshot_pruned", "cancelled", "checkpoint_changed"} {
		t.Run(cause, func(t *testing.T) {
			w, a, b := restoredPair(t)
			ctx := t.Context()
			a.put("a", "committed on the first page")
			observeDivergence(t, a, b)
			authorizeResetMode(t, a, b, true)
			b.engine.Batch = 1
			// The first request is already connected. Interrupt the next one
			// before the final page can discard the peer's three later keys.
			w.onSnapshot = func(string) { w.faults.down[a.id] = true }
			run := must(b.engine.FullSync(ctx, a.id, stream, true))
			if err := b.engine.Resync(ctx, a.id, stream); err == nil {
				t.Fatal("expected interrupted snapshot")
			}
			w.onSnapshot = nil
			delete(w.faults.down, a.id)
			mid := must(b.store.Federation().FullSync(ctx, run.ID))
			before := b.state(a)
			if mid.Cursor == "" || !mid.Forced || len(before.Items) != 5 || before.Items["a"].Value != "committed on the first page" {
				t.Fatalf("first page not committed: %+v, %v", mid, before.Items)
			}
			c := must(a.store.Outbox().Cursor(ctx, b.id, stream))
			switch cause {
			case "sender_restart":
				a = w.startAt(t, a.store, a.blobs, a.clock.Add(time.Second))
				a.kind.Subscribe(stream, b.id)
			case "snapshot_pruned":
				if n := must(a.store.Snapshots().PruneSnapshots(ctx, a.clock.Add(time.Hour))); n != 1 {
					t.Fatalf("pruned %d snapshots, want 1", n)
				}
			case "cancelled":
				if err := a.store.Outbox().CancelCursorReset(ctx, b.id, stream, c.ResetRequestedAt); err != nil {
					t.Fatal(err)
				}
			case "checkpoint_changed":
				checkpoint := c.ResetCheckpoint
				checkpoint.ID = outbox.NewID()
				if err := a.store.Outbox().BindSnapshotReceipt(ctx, b.id, stream, checkpoint); err != nil {
					t.Fatal(err)
				}
			}
			if err := b.engine.Resync(ctx, a.id, stream); err != nil {
				t.Fatal(err)
			}
			failed := must(b.store.Federation().FullSync(ctx, run.ID))
			m := must(b.store.Outbox().Applied(ctx, a.id, stream))
			if failed.Status != retentionapi.RunFailed || failed.Message != m.DivergedMessage || m.DivergedAt.IsZero() ||
				len(b.resyncs()) != 0 || !equalItems(b.state(a).Items, before.Items) {
				t.Fatalf("expired page changed the receiver or stayed runnable: %+v, items %v", failed, b.state(a).Items)
			}
			if got := must(a.store.Outbox().Cursor(ctx, b.id, stream)); got.DivergedAt.IsZero() || !got.ResetRequestedAt.IsZero() {
				t.Fatalf("unexpected cursor after expired page: %+v", got)
			}
			if r := resyncPeer(t, a, b, true); r.Status != retentionapi.RunFailed || !equalItems(b.state(a).Items, before.Items) {
				t.Fatalf("retry without a new operator request: %+v", r)
			}
			authorizeResetMode(t, a, b, true)
			if r := resyncPeer(t, a, b, true); r.Status != retentionapi.RunCompleted || !r.Forced || r.ID == run.ID {
				t.Fatalf("new operator reset: %+v", r)
			}
			assertReset(t, a, b)
			converged(t, b, a)
		})
	}
}

// A backup can capture the origin while a member's ordinary full sync has
// applied its snapshot but not yet pulled what follows. After the restore,
// that catch-up pull answers DIVERGED. Only an operator reset recovers the
// member, so the run must fail with the receiver's message, as a refused
// snapshot does. Retried instead, it held the stream flagged and swallowed
// every later automatic request from the origin (#2647).
func TestUnitCatchUpDivergenceFailsTheRun(t *testing.T) {
	w, a, b := pushed(t)
	a.put("base", "at backup")
	a.run(streamsync.SendKind)
	var run model.FullSyncRun
	a = restorePoint(t, w, a, func(ctx context.Context) error {
		for i := range 3 {
			if _, err := a.kind.Commit(ctx, a.engine, stream, streamtest.Change{Type: streamtest.Put, Key: fmt.Sprint("late-", i), Value: "after backup"}, nil); err != nil {
				return err
			}
		}
		if err := a.engine.Dispatch(ctx, b.id, stream); err != nil {
			return err
		}
		var err error
		if run, err = b.engine.FullSync(ctx, a.id, stream, false); err != nil {
			return err
		}
		// The snapshot is served; the origin is cut off before the pull
		// that follows it.
		w.onSnapshot = func(string) {
			w.onSnapshot = nil
			w.faults.down[a.id] = true
		}
		if err := b.engine.Resync(ctx, a.id, stream); err == nil {
			return errors.New("the catch-up pull reached the cut-off origin")
		}
		return nil
	})
	delete(w.faults.down, a.id)
	ctx := t.Context()
	if r := must(b.store.Federation().FullSync(ctx, run.ID)); r.Status.Terminal() || r.Phase != model.FullSyncStream {
		t.Fatalf("run before the restored origin answers %+v, want one catching up", r)
	}
	before := b.state(a)
	b.run(streamsync.FullSyncKind)
	failed := must(b.store.Federation().FullSync(ctx, run.ID))
	m := must(b.store.Outbox().Applied(ctx, a.id, stream))
	if failed.Status != retentionapi.RunFailed || failed.Finished.IsZero() || m.DivergedAt.IsZero() ||
		!strings.Contains(m.DivergedMessage, "which the peer does not hold") || failed.Message != m.DivergedMessage {
		t.Fatalf("catch-up divergence: run %+v, marker %+v", failed, m)
	}
	if len(b.resyncs()) != 0 || !equalItems(b.state(a).Items, before.Items) {
		t.Fatalf("failed run left flags %+v or changed items %v", b.resyncs(), b.state(a).Items)
	}
	// The origin's next automatic request starts a run of its own, which
	// is refused at the snapshot with the same message.
	next := resyncPeer(t, a, b, false)
	if next.ID == run.ID || next.Status != retentionapi.RunFailed || next.Message != m.DivergedMessage {
		t.Fatalf("automatic request after the failed run: %+v", next)
	}
}
