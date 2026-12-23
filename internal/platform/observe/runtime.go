package observe

import (
	"context"
	"math"
	"runtime"
	"runtime/metrics"
	"time"

	"go.opentelemetry.io/otel/metric"
)

// RegisterRuntime registers on m the Go runtime and process collectors: heap
// in use, heap limit, goroutines, processors, garbage collection pause time
// and the process start time, which reports started: the caller takes the
// timestamp, because only it knows when the process began its work. Process
// CPU time is added on Unix, and resident memory and open file descriptors
// on Linux.
//
// It panics on a registration error, which means a duplicate or malformed
// instrument name: a programming error, never a runtime condition.
//
// OBS-04: Go runtime and process start time.
func RegisterRuntime(m metric.Meter, started time.Time) {
	heap := must(m.Int64ObservableGauge("artifactweave_runtime_heap_in_use_bytes"))
	limit := must(m.Int64ObservableGauge("artifactweave_runtime_heap_limit_bytes"))
	goroutines := must(m.Int64ObservableGauge("artifactweave_runtime_goroutines"))
	processors := must(m.Int64ObservableGauge("artifactweave_runtime_processors"))
	pause := must(m.Float64ObservableCounter("artifactweave_runtime_gc_pause_seconds_total"))
	start := must(m.Float64ObservableGauge("artifactweave_process_start_time_seconds"))
	must(m.RegisterCallback(func(_ context.Context, observer metric.Observer) error {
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
	registerLinuxProcess(m)
}

// must checks declarations with static names and units during startup.
func must[T any](instrument T, err error) T {
	if err != nil {
		panic(err)
	}
	return instrument
}
