package artifacts

import (
	"context"

	"go.opentelemetry.io/otel/metric"

	"github.com/weaveplatform/artifactweave/internal/artifacts/core/usage"
)

func registerCapacityMetrics(meters metric.MeterProvider, sampler *usage.Sampler, disk *usage.Capacity) {
	m := meters.Meter("github.com/weaveplatform/artifactweave/internal/artifacts")
	sampler.RegisterMetrics(m)
	registerDiskMetrics(m, disk)
}

// OBS-04: Application data disk.
func registerDiskMetrics(m metric.Meter, disk *usage.Capacity) {
	used := capacityMetric(m.Int64ObservableGauge("app_disk_used_bytes"))
	free := capacityMetric(m.Int64ObservableGauge("app_disk_free_bytes"))
	capacityMetric(m.RegisterCallback(func(ctx context.Context, observer metric.Observer) error {
		total, allocated, err := disk.Measure(ctx)
		if err == nil {
			observer.ObserveInt64(used, allocated)
			observer.ObserveInt64(free, total-allocated)
		}
		return nil
	}, used, free))
}

// capacityMetric checks declarations with static names and units.
func capacityMetric[T any](instrument T, err error) T {
	if err != nil {
		panic(err)
	}
	return instrument
}
