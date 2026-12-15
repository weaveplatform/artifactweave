package app

import (
	"context"
	"os"
	"strconv"
	"strings"

	"go.opentelemetry.io/otel/metric"
)

// OBS-04: Linux resident memory and file descriptors.
func registerLinuxProcessMetrics(m metric.Meter) {
	memory := appMetric(m.Int64ObservableGauge("artifactweave_process_resident_memory_bytes"))
	fds := appMetric(m.Int64ObservableGauge("artifactweave_process_open_fds"))
	appMetric(m.RegisterCallback(func(_ context.Context, observer metric.Observer) error {
		if resident, ok := residentBytes(); ok {
			observer.ObserveInt64(memory, resident)
		}
		if entries, err := os.ReadDir("/proc/self/fd"); err == nil {
			// Reading this directory supplies a transient descriptor of its own.
			observer.ObserveInt64(fds, int64(len(entries)-1))
		}
		return nil
	}, memory, fds))
}

func residentBytes() (int64, bool) {
	data, err := os.ReadFile("/proc/self/statm")
	if err != nil {
		return 0, false
	}
	fields := strings.Fields(string(data))
	if len(fields) < 2 {
		return 0, false
	}
	pages, err := strconv.ParseInt(fields[1], 10, 64)
	return pages * int64(os.Getpagesize()), err == nil
}
