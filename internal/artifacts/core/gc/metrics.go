package gc

import (
	"context"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// OBS-04: Garbage collection passes.

// NewPassRecorder records the result of each garbage-collection pass. The
// local quantities do not include a JFrog GC strategy or timestamp labels.
func NewPassRecorder(meters metric.MeterProvider) func(Report, time.Duration, error) {
	if meters == nil {
		return nil
	}
	m := meters.Meter("github.com/weaveplatform/artifactweave/internal/artifacts")
	passes := passCounter(m, "artifactweave.gc.passes")
	blobs := passCounter(m, "artifactweave.gc.blobs.deleted")
	bytes := passCounter(m, "artifactweave.gc.bytes.freed", metric.WithUnit("By"))
	trash := passCounter(m, "artifactweave.gc.trash.purged")
	uploads := passCounter(m, "artifactweave.gc.uploads.reaped")
	duration, err := m.Float64Histogram("artifactweave.gc.pass.duration", metric.WithUnit("s"))
	if err != nil {
		panic(err)
	}
	return func(report Report, elapsed time.Duration, err error) {
		ctx := context.Background()
		outcome := "completed"
		switch {
		case report.Skipped:
			outcome = "skipped"
		case err != nil:
			outcome = "failed"
		}
		passes.Add(ctx, 1, metric.WithAttributes(attribute.String("outcome", outcome)))
		if report.Skipped {
			return
		}
		duration.Record(ctx, elapsed.Seconds())
		blobs.Add(ctx, int64(report.BlobsDeleted)+int64(report.OrphansDeleted))
		bytes.Add(ctx, report.BytesFreed)
		trash.Add(ctx, int64(report.TrashPurged))
		uploads.Add(ctx, int64(report.UploadsReaped))
	}
}

func passCounter(m metric.Meter, name string, opts ...metric.Int64CounterOption) metric.Int64Counter {
	counter, err := m.Int64Counter(name, opts...)
	if err != nil {
		panic(err)
	}
	return counter
}
