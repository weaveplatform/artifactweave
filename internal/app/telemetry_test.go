package app

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"

	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/platform/observe/observetest"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

func TestUnitModulesReceiveMeters(t *testing.T) {
	provider := sdkmetric.NewMeterProvider()
	defer func() {
		if err := provider.Shutdown(t.Context()); err != nil {
			t.Error(err)
		}
	}()
	for _, shared := range []bool{true, false} {
		deps := moduleDeps{store: struct{ moduleStore }{}}
		if shared {
			deps.meters = provider
		}
		mods, err := buildModules(t.Context(), config.Default(), deps)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range []interface{ Meters() metric.MeterProvider }{mods.artifacts, mods.workers, mods.releases} {
			if shared {
				if m.Meters() != provider {
					t.Fatalf("%T received %T", m, m.Meters())
				}
			} else if _, ok := m.Meters().(noop.MeterProvider); !ok {
				t.Fatalf("%T defaulted to %T", m, m.Meters())
			}
		}
		if err := mods.closeSandbox(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAccRuntimeExportsWorkQueueMetrics(t *testing.T) {
	rt, _ := cleanupRuntime(t, testConfig(t))
	const kind = "metrics-test"
	// RunDue settles the periodic item synchronously. The second key remains
	// pending at collection so the existing gauges have a kind to observe.
	if err := rt.Work.HandleEvery(kind, time.Hour, func(context.Context, work.WorkItem) error { return nil }); err != nil {
		t.Fatal(err)
	}
	enqueue := func(key string) {
		t.Helper()
		if err := rt.Store.Tx(t.Context(), func(ctx context.Context) error { return rt.Work.Enqueue(ctx, kind, key, nil) }); err != nil {
			t.Fatal(err)
		}
	}
	enqueue("complete")
	if n, err := rt.Work.RunDue(t.Context(), kind); err != nil || n != 1 {
		t.Fatalf("ran %d: %v", n, err)
	}
	enqueue("pending")
	var text strings.Builder
	if err := rt.Telemetry.WriteText(t.Context(), &text, nil); err != nil {
		t.Fatal(err)
	}
	f := observetest.Parse(t, text.String())
	for _, row := range []struct {
		name   string
		labels map[string]string
		want   float64
	}{
		{"artifactweave_work_runs_total", map[string]string{"kind": kind, "outcome": "completed"}, 1},
		{"artifactweave_work_items", map[string]string{"kind": kind, "state": "pending"}, 1},
	} {
		if v, ok := f.Value(row.name, row.labels); !ok || v != row.want {
			t.Fatalf("%s %v = %v, %v\n%s", row.name, row.labels, v, ok, &text)
		}
	}
	if age, ok := f.Value("artifactweave_work_oldest_pending_seconds", map[string]string{"kind": kind}); !ok || age < 0 {
		t.Fatalf("age %v, %v\n%s", age, ok, &text)
	}
}

func TestAccRuntimeCloseShutsTelemetryDown(t *testing.T) {
	rt, closeRuntime := cleanupRuntime(t, testConfig(t))
	closeStore := rt.closeStore
	rt.closeStore = func() error {
		if err := rt.Telemetry.WriteText(t.Context(), io.Discard, nil); !errors.Is(err, sdkmetric.ErrReaderShutdown) {
			t.Errorf("before store close: %v", err)
		}
		return closeStore()
	}
	closeRuntime()
	if err := rt.Telemetry.WriteText(t.Context(), io.Discard, nil); !errors.Is(err, sdkmetric.ErrReaderShutdown) {
		t.Fatal(err)
	}
}
