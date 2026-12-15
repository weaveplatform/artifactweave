package gc_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/core/gc"
	"github.com/weaveplatform/artifactweave/internal/platform/observe"
	"github.com/weaveplatform/artifactweave/internal/platform/observe/observetest"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

func TestUnitOnPassReportsEveryPass(t *testing.T) {
	world := newWorld(t)
	world.trashOff(t)
	world.deploy(t, "f.txt", "collected fixture")
	world.remove(t, "f.txt")
	world.advance(gc.DefaultGrace + time.Minute)

	telemetry, err := observe.New(observe.Options{Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := telemetry.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	record := gc.NewPassRecorder(telemetry.Meters())
	type pass struct {
		report   gc.Report
		duration time.Duration
		err      error
	}
	var passes []pass
	runPass := func(store gc.Store) (gc.Report, error) {
		t.Helper()
		c, err := gc.New(store, world.blobs, gc.Options{
			Now: world.now, OnPass: func(report gc.Report, duration time.Duration, err error) {
				passes = append(passes, pass{report, duration, err})
				record(report, duration, err)
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		return c.Run(t.Context())
	}
	complete, err := runPass(world.db)
	if err != nil || complete.BlobsDeleted != 1 || complete.BytesFreed != int64(len("collected fixture")) {
		t.Fatalf("completed pass: %+v, %v", complete, err)
	}
	failed, err := runPass(failing{Store: world.db, acquire: errBoom})
	if !errors.Is(err, errBoom) || failed.Skipped {
		t.Fatalf("failed pass: %+v, %v", failed, err)
	}
	now := world.now()
	ok, err := world.db.Leases().Acquire(t.Context(), work.Lease{
		Name: "storage-gc", Holder: "elsewhere", Acquired: now, Expires: now.Add(time.Hour),
	}, now)
	if err != nil || !ok {
		t.Fatalf("hold GC lease: %t, %v", ok, err)
	}
	skipped, err := runPass(world.db)
	if err != nil || !skipped.Skipped {
		t.Fatalf("skipped pass: %+v, %v", skipped, err)
	}
	if len(passes) != 3 {
		t.Fatalf("OnPass called %d times, want 3", len(passes))
	}
	for i, want := range []pass{{report: complete}, {report: failed, err: errBoom}, {report: skipped}} {
		got := passes[i]
		// A pass that finishes within one clock tick has zero elapsed time.
		if got.report != want.report || !errors.Is(got.err, want.err) || got.duration < 0 {
			t.Errorf("pass %d callback: %+v, want %+v and a nonnegative duration", i+1, got, want)
		}
	}
	var out strings.Builder
	if err := telemetry.WriteText(t.Context(), &out, nil); err != nil {
		t.Fatal(err)
	}
	families := observetest.Parse(t, out.String())
	for _, outcome := range []string{"completed", "failed", "skipped"} {
		if value, ok := families.Value("artifactweave_gc_passes_total", map[string]string{"outcome": outcome}); !ok || value != 1 {
			t.Errorf("passes with outcome %s: %v, present %t", outcome, value, ok)
		}
	}
	for name, want := range map[string]float64{
		"artifactweave_gc_pass_duration_seconds_count": 2,
		"artifactweave_gc_pass_duration_seconds_sum":   passes[0].duration.Seconds() + passes[1].duration.Seconds(),
		"artifactweave_gc_blobs_deleted_total":         1,
		"artifactweave_gc_bytes_freed_bytes_total":     float64(complete.BytesFreed),
		"artifactweave_gc_trash_purged_total":          0,
		"artifactweave_gc_uploads_reaped_total":        0,
	} {
		if got, ok := families.Value(name, nil); !ok || got != want {
			t.Errorf("%s: %v, present %t, want %v", name, got, ok, want)
		}
	}
}
