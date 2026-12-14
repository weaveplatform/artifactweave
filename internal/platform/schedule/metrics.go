package schedule

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
)

type instruments struct {
	fires, runs   metric.Int64Counter
	duration, lag metric.Float64Histogram
}

// An invalid item can supply any string. Only the dispatcher knows the bounded set.
func kindLabel(kind string, handlers map[string]Handler) attribute.KeyValue {
	if kind == "" || handlers[kind] == nil {
		kind = "other"
	}
	return attribute.String("kind", kind)
}

func (s *Service) metrics() *instruments {
	// Register binds instruments before concurrent use. Direct Tick or
	// Execute calls can also use the provider without mutating the service.
	if s.instruments != nil {
		return s.instruments
	}
	if _, disabled := s.Meters.(noop.MeterProvider); s.Meters == nil || disabled {
		return nil
	}
	m := s.Meters.Meter("github.com/weaveplatform/artifactweave/internal/platform/schedule")
	var i instruments
	var err error
	i.fires, err = m.Int64Counter("artifactweave.schedule.fires", metric.WithDescription("Scheduled occurrences enqueued"))
	if err != nil {
		panic(err)
	}
	i.runs, err = m.Int64Counter("artifactweave.schedule.runs", metric.WithDescription("Schedule dispatch outcomes"))
	if err != nil {
		panic(err)
	}
	i.duration, err = m.Float64Histogram("artifactweave.schedule.run.duration",
		metric.WithDescription("Schedule handler duration"), metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(0.005, 0.025, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 300))
	if err != nil {
		panic(err)
	}
	i.lag, err = m.Float64Histogram("artifactweave.schedule.lag",
		metric.WithDescription("Time from scheduled fire to handler start"), metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(0.1, 0.5, 1, 2.5, 5, 10, 30, 60, 300, 900, 3600))
	if err != nil {
		panic(err)
	}
	return &i
}

func (m *instruments) recordRun(ctx context.Context, kind attribute.KeyValue, outcome string) {
	if m != nil {
		m.runs.Add(ctx, 1, metric.WithAttributes(kind, attribute.String("outcome", outcome)))
	}
}
