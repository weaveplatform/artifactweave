package observe_test

import (
	"errors"
	"runtime"
	"testing"
	"time"

	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"

	"github.com/weaveplatform/artifactweave/internal/platform/observe"
	"github.com/weaveplatform/artifactweave/internal/platform/observe/observetest"
)

// collectorScope is the scope the composition root registers these collectors
// under. The collectors take a meter and never name a scope, so the tests name
// the one production uses.
const collectorScope = "github.com/weaveplatform/artifactweave/internal/artifacts"

func TestUnitMetricsRuntime(t *testing.T) {
	tel := observetest.New(t)
	started := time.Now().Add(-time.Second)
	observe.RegisterRuntime(tel.Meters().Meter(collectorScope), started)
	f := observetest.Collect(t, tel)
	for _, name := range []string{
		"artifactweave_runtime_heap_in_use_bytes", "artifactweave_runtime_heap_limit_bytes",
		"artifactweave_runtime_goroutines", "artifactweave_runtime_processors",
	} {
		if value, ok := f.Value(name, nil); !ok || value <= 0 || f.Type(name) != "gauge" {
			t.Errorf("%s: %v, present %t, type %q", name, value, ok, f.Type(name))
		}
	}
	f.CheckValue(t, "artifactweave_runtime_processors", nil, float64(runtime.NumCPU()))
	f.CheckValue(t, "artifactweave_process_start_time_seconds", nil, float64(started.UnixNano())/float64(time.Second))
	if value, ok := f.Value("artifactweave_runtime_gc_pause_seconds_total", nil); !ok || value < 0 || f.Type("artifactweave_runtime_gc_pause_seconds_total") != "counter" {
		t.Errorf("GC pause time: %v, present %t, type %q", value, ok, f.Type("artifactweave_runtime_gc_pause_seconds_total"))
	}
	cpu := runtime.GOOS != "windows" // The hosted unit matrix is Linux, macOS and Windows.
	linux := runtime.GOOS == "linux"
	for _, row := range []struct {
		name string
		kind string
		want bool
	}{
		{"artifactweave_process_cpu_seconds_total", "counter", cpu},
		{"artifactweave_process_resident_memory_bytes", "gauge", linux},
		{"artifactweave_process_open_fds", "gauge", linux},
	} {
		if value, ok := f.Value(row.name, nil); f.Has(row.name) != row.want || row.want && (!ok || value <= 0 || f.Type(row.name) != row.kind) {
			t.Errorf("%s on %s: %v, present %t, want present %t with type %s", row.name, runtime.GOOS, value, ok, row.want, row.kind)
		}
	}
	if len(f.Labels()) != 0 {
		t.Errorf("process families contain labels: %v", f.Labels())
	}
}

// failingMeter accepts every instrument and refuses the callback, the one
// registration error a meter can return for names the SDK accepts.
type failingMeter struct{ noop.Meter }

func (failingMeter) RegisterCallback(metric.Callback, ...metric.Observable) (metric.Registration, error) {
	return nil, errors.New("refused")
}

func TestUnitCollectorRegistrationFailurePanics(t *testing.T) {
	defer func() {
		err, ok := recover().(error)
		if !ok || err.Error() != "refused" {
			t.Fatalf("recovered %v, want the meter's registration error", err)
		}
	}()
	observe.RegisterRuntime(failingMeter{}, time.Now())
	t.Fatal("RegisterRuntime returned after a refused callback registration")
}
