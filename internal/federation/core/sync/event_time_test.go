package sync_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/federation/core/model"
	streamsync "github.com/weaveplatform/artifactweave/internal/federation/core/sync"
	"github.com/weaveplatform/artifactweave/internal/federation/core/sync/streamtest"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/outbox"
	retentionapi "github.com/weaveplatform/artifactweave/internal/retention/api"
)

func TestUnitPeerEventTimeAdmission(t *testing.T) {
	for _, path := range []string{"push", "pull", "snapshot", "catch-up"} {
		t.Run(path, func(t *testing.T) {
			for _, tc := range []struct {
				name             string
				allowance, ahead time.Duration
				refuse           bool
			}{
				{"within", 0, time.Second, false},
				{"boundary", 0, 5 * time.Minute, false},
				{"atomic_refusal", 0, 5*time.Minute + time.Millisecond, true},
				{"override_boundary", 10 * time.Minute, 10 * time.Minute, false},
				{"override_atomic_refusal", time.Second, time.Second + time.Millisecond, true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					checkEventTime(t, path, tc.allowance, tc.ahead, tc.refuse)
				})
			}
		})
	}
}

func checkEventTime(t *testing.T, path string, allowance, ahead time.Duration, refuse bool) {
	t.Helper()
	ctx := t.Context()
	w, a, b := pushed(t)
	b.engine.FutureEventAllowance = allowance
	b.engine.Batch = 2
	a.put("a", "first")
	a.put("b", "second")
	a.run(streamsync.SendKind)
	before := b.state(a)
	marker := func() outbox.AppliedMarker {
		return must(b.store.Outbox().Applied(ctx, a.id, stream))
	}
	at := marker()
	if at.LastSeq != 2 {
		t.Fatal("missing accepted checkpoint")
	}
	appendPage := func() {
		*a.clock = t0.Add(ahead - time.Millisecond)
		a.commit(streamtest.Change{Type: streamtest.Put, Key: "c", Content: []byte("first blob")})
		*a.clock = t0.Add(ahead)
		a.put("d", "private change")
	}

	var cursor string
	if path == "catch-up" {
		w.onPull = func(after int64) {
			w.onPull = nil
			if after != at.LastSeq {
				t.Fatal("catch-up did not start at the snapshot")
			}
			appendPage()
		}
	} else {
		appendPage()
	}
	var err error
	switch path {
	case "push":
		err = a.engine.Dispatch(ctx, b.id, stream)
	case "pull":
		pair(t, a, b, fed, model.DeliveryPulled, model.DeliveryPull)
		err = b.engine.PullFrom(ctx, a.id, stream)
	case "snapshot", "catch-up":
		w.onSnapshot = func(next string) { cursor = next }
		must(b.engine.FullSync(ctx, a.id, stream, false))
		err = b.engine.Resync(ctx, a.id, stream)
	}
	if !refuse {
		if err != nil || marker().Position() != a.position(4) || w.fetches != 1 {
			t.Fatalf("delivery error %v, applied %d, fetches %d", err, marker().LastSeq, w.fetches)
		}
		converged(t, b, a)
		last := 4
		if path == "snapshot" {
			last = 2 // Reconciliation applies state without replaying events.
		}
		wantApplied(t, b.applied(a), seqs(1, last))
		next := b.put("local", "after remote").Time
		if next.Wall != t0.Add(ahead).UnixMilli() || next.Logical == 0 {
			t.Fatal("accepted event did not order before the next local change")
		}
		return
	}
	if !errors.Is(err, kernel.ErrInvalid) || !strings.Contains(err.Error(), "Correct the source clock") ||
		!strings.Contains(err.Error(), "fullSync") || strings.Contains(err.Error(), "private change") {
		t.Fatalf("expected a redacted clock refusal with recovery instructions on %s", path)
	}
	if !reflect.DeepEqual(b.state(a), before) || marker() != at || a.cursor(b) != at.LastSeq ||
		w.fetches != 0 || len(b.failed()) != 0 {
		t.Fatal("refusal changed receiver state, fetched content or advanced delivery")
	}
	if path == "snapshot" || path == "catch-up" {
		run := b.runs()[0]
		if !strings.Contains(run.Message, "peer event time") || run.Status != retentionapi.RunInProgress {
			t.Fatal("full sync lost the clock refusal")
		}
		if path == "snapshot" && (cursor == "" || run.Cursor != cursor || run.LastKey != "b" || run.Phase != model.FullSyncSnapshot) {
			t.Fatal("refusal moved the snapshot cursor")
		}
		if path == "catch-up" && (run.SnapshotSeq != at.LastSeq || run.Phase != model.FullSyncStream) {
			t.Fatal("refusal moved catch-up past the last accepted checkpoint")
		}
	}
	// The two accepted HLCs at t0 had counters 0 and 1. Merging left
	// the receiver at 2. Even observing just the first new entry would
	// change the next local timestamp.
	if got := b.put("local", "after refusal").Time; got != (outbox.HLC{Wall: t0.UnixMilli(), Logical: 3}) {
		t.Fatalf("refusal advanced the logical clock to %s", got)
	}
}
