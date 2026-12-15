//go:build unix

package app

import (
	"context"
	"syscall"
	"time"

	"go.opentelemetry.io/otel/metric"
)

// OBS-04: Unix process CPU time.
func registerProcessCPU(m metric.Meter) {
	cpu := appMetric(m.Float64ObservableCounter("artifactweave_process_cpu_seconds_total"))
	appMetric(m.RegisterCallback(func(_ context.Context, observer metric.Observer) error {
		var stats syscall.Rusage
		if err := syscall.Getrusage(syscall.RUSAGE_SELF, &stats); err == nil {
			total := stats.Utime.Nano() + stats.Stime.Nano()
			observer.ObserveFloat64(cpu, float64(total)/float64(time.Second))
		}
		return nil
	}, cpu))
}
