package app

import (
	"context"
	"math"
	"runtime"
	"runtime/metrics"
	"time"

	"go.opentelemetry.io/otel/metric"
)

const artifactMetricsScope = "github.com/weaveplatform/artifactweave/internal/artifacts"

// OBS-04: Go runtime and process start time.
func registerRuntimeMetrics(m metric.Meter, started time.Time) {
	heap := appMetric(m.Int64ObservableGauge("artifactweave_runtime_heap_in_use_bytes"))
	limit := appMetric(m.Int64ObservableGauge("artifactweave_runtime_heap_limit_bytes"))
	goroutines := appMetric(m.Int64ObservableGauge("artifactweave_runtime_goroutines"))
	processors := appMetric(m.Int64ObservableGauge("artifactweave_runtime_processors"))
	pause := appMetric(m.Float64ObservableCounter("artifactweave_runtime_gc_pause_seconds_total"))
	start := appMetric(m.Float64ObservableGauge("artifactweave_process_start_time_seconds"))
	appMetric(m.RegisterCallback(func(_ context.Context, observer metric.Observer) error {
		var memory runtime.MemStats
		runtime.ReadMemStats(&memory)
		samples := []metrics.Sample{{Name: "/gc/gomemlimit:bytes"}}
		metrics.Read(samples)
		observer.ObserveInt64(heap, int64(min(memory.HeapInuse, math.MaxInt64)))
		observer.ObserveInt64(limit, int64(min(samples[0].Value.Uint64(), math.MaxInt64)))
		observer.ObserveInt64(goroutines, int64(runtime.NumGoroutine()))
		observer.ObserveInt64(processors, int64(runtime.NumCPU()))
		observer.ObserveFloat64(pause, float64(memory.PauseTotalNs)/float64(time.Second))
		observer.ObserveFloat64(start, float64(started.UnixNano())/float64(time.Second))
		return nil
	}, heap, limit, goroutines, processors, pause, start))
	registerProcessCPU(m)
	registerLinuxProcessMetrics(m)
}

// appMetric checks declarations with static names and units during startup.
func appMetric[T any](instrument T, err error) T {
	if err != nil {
		panic(err)
	}
	return instrument
}
