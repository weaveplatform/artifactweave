package usage

import (
	"context"
	"time"

	"go.opentelemetry.io/otel/metric"
)

// OBS-04: Storage usage snapshot.

// RegisterMetrics exposes completed snapshots and their age on m.
func (s *Sampler) RegisterMetrics(m metric.Meter) {
	binaries := sampleMetric(m.Int64ObservableGauge("jfrt_stg_summary_checkpoint_binaries_total"))
	binaryBytes := sampleMetric(m.Int64ObservableGauge("jfrt_stg_summary_checkpoint_binaries_size_bytes"))
	checkpoint := sampleMetric(m.Int64ObservableGauge("jfrt_stg_summary_checkpoint_time_total"))
	files := sampleMetric(m.Int64ObservableGauge("jfrt_stg_summary_files_total"))
	folders := sampleMetric(m.Int64ObservableGauge("jfrt_stg_summary_folders_total"))
	size := sampleMetric(m.Int64ObservableGauge("jfrt_stg_summary_size_bytes"))
	items := sampleMetric(m.Int64ObservableGauge("artifactweave.storage.items"))
	age := sampleMetric(m.Float64ObservableGauge("artifactweave.storage.sample.age", metric.WithUnit("s")))
	sampleMetric(m.RegisterCallback(func(_ context.Context, observer metric.Observer) error {
		summary, at, ok := s.Latest()
		if !ok {
			return nil
		}
		observer.ObserveInt64(binaries, summary.BinariesCount)
		observer.ObserveInt64(binaryBytes, summary.BinariesSize)
		observer.ObserveInt64(checkpoint, at.UnixMilli())
		observer.ObserveInt64(files, summary.ArtifactsCount)
		observer.ObserveInt64(folders, summary.ItemsCount-summary.ArtifactsCount)
		observer.ObserveInt64(size, summary.ArtifactsSize)
		observer.ObserveInt64(items, summary.ItemsCount)
		observer.ObserveFloat64(age, time.Since(at).Seconds())
		return nil
	}, binaries, binaryBytes, checkpoint, files, folders, size, items, age))
}

func sampleMetric[T any](instrument T, err error) T {
	if err != nil {
		panic(err)
	}
	return instrument
}
