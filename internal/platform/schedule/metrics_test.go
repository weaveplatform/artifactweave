package schedule_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/platform/observe/observetest"
	"github.com/weaveplatform/artifactweave/internal/platform/schedule"
	"github.com/weaveplatform/artifactweave/internal/platform/store/inmem"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

func TestUnitScheduleMetrics(t *testing.T) {
	ctx := t.Context()
	tel := observetest.New(t)
	store := inmem.New(memtx.New())
	now := instant(t, "2026-11-19T00:00:00Z")
	svc := &schedule.Service{Store: store, Now: func() time.Time { return now }, Meters: tel.Meters()}
	queue, err := work.New(store, work.Options{Now: svc.Now})
	if err != nil {
		t.Fatal(err)
	}
	ref := schedule.Reference{Kind: "cleanup", Key: "private/policy"}
	var failure error
	handlers := map[string]schedule.Handler{ref.Kind: func(context.Context, schedule.Trigger) error {
		now = now.Add(250 * time.Millisecond)
		return failure
	}}
	if err := svc.Register(queue, handlers); err != nil {
		t.Fatal(err)
	}
	configure := func(enabled bool) {
		t.Helper()
		if _, err := svc.Configure(ctx, ref, "0 * * * * ?", "", enabled); err != nil {
			t.Fatal(err)
		}
	}
	next := func() work.WorkItem {
		t.Helper()
		now = now.Truncate(time.Minute).Add(time.Minute + 2*time.Second)
		if n, err := svc.Tick(ctx, 10); n != 1 || err != nil {
			t.Fatalf("tick = %d, %v", n, err)
		}
		items, err := store.WorkQueue().Lease(ctx, work.WorkLease{
			Kinds: []string{schedule.WorkKind}, Holder: "worker", Limit: 1, Now: now, Until: now.Add(10 * time.Minute),
		})
		if err != nil || len(items) != 1 {
			t.Fatalf("lease = %v, %v", items, err)
		}
		return items[0]
	}
	configure(true)
	if err := svc.Execute(ctx, next(), handlers); err != nil {
		t.Fatal(err)
	}
	f := observetest.Collect(t, tel)
	kind := map[string]string{"kind": ref.Kind}
	f.CheckValue(t, "artifactweave_schedule_fires_total", kind, 1)
	f.CheckValue(t, "artifactweave_schedule_runs_total", map[string]string{"kind": ref.Kind, "outcome": "completed"}, 1)
	f.CheckValue(t, "artifactweave_schedule_lag_seconds_sum", kind, 2)
	f.CheckValue(t, "artifactweave_schedule_run_duration_seconds_sum", kind, .25)
	failure = errFailure
	if err := svc.Execute(ctx, next(), handlers); !errors.Is(err, errFailure) {
		t.Fatal(err)
	}
	item := next()
	configure(false)
	if err := svc.Execute(ctx, item, handlers); err != nil {
		t.Fatal(err)
	}
	item.Key = "wrong"
	if err := svc.Execute(ctx, item, handlers); !errors.Is(err, work.ErrPermanent) {
		t.Fatal(err)
	}
	f = observetest.Collect(t, tel)
	f.CheckValue(t, "artifactweave_schedule_fires_total", kind, 3)
	for _, outcome := range []string{"completed", "failed", "stale", "invalid"} {
		f.CheckValue(t, "artifactweave_schedule_runs_total", map[string]string{"kind": ref.Kind, "outcome": outcome}, 1)
	}
	f.CheckValue(t, "artifactweave_schedule_run_duration_seconds_count", kind, 2)
	f.CheckValue(t, "artifactweave_schedule_lag_seconds_count", kind, 2)
	t.Run("no_key_label", func(t *testing.T) {
		if err := svc.Execute(ctx, work.WorkItem{}, handlers); !errors.Is(err, work.ErrPermanent) {
			t.Fatal(err)
		}
		other := map[string]string{"kind": "other", "outcome": "invalid"}
		observetest.Collect(t, tel).CheckValue(t, "artifactweave_schedule_runs_total", other, 1)
		ref.Kind = "supplied-by-payload"
		configure(true)
		if err := svc.Execute(ctx, next(), handlers); !errors.Is(err, work.ErrPermanent) {
			t.Fatal(err)
		}
		f := observetest.Collect(t, tel)
		f.CheckValue(t, "artifactweave_schedule_runs_total", other, 2)
		f.CheckValue(t, "artifactweave_schedule_fires_total", map[string]string{"kind": "other"}, 1)
		if !slices.Equal(f.Labels(), []string{"kind", "le", "outcome"}) || slices.Contains(f.LabelValues(), ref.Key) || slices.Contains(f.LabelValues(), ref.Kind) {
			t.Errorf("labels %v values %v", f.Labels(), f.LabelValues())
		}
	})
}
