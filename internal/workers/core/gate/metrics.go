package gate

import (
	"context"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/workers/core/catalogue"
	"github.com/weaveplatform/artifactweave/internal/workers/core/execute"
)

type beforeSeries struct{ action, decision string }

type beforeMetrics struct {
	duration metric.Float64Histogram
	labels   map[beforeSeries]metric.MeasurementOption
}

func newBeforeMetrics(provider metric.MeterProvider) *beforeMetrics {
	if _, disabled := provider.(noop.MeterProvider); provider == nil || disabled {
		return nil
	}
	duration, err := provider.Meter(execute.MeterName).Float64Histogram("artifactweave.workers.before_action.duration",
		metric.WithDescription("Time an artifact operation waited for all before-action workers"), metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(0.005, 0.025, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 300))
	if err != nil {
		panic(err)
	}
	// The action catalogue is fixed, so requests need no label allocation or cache lock.
	labels := make(map[beforeSeries]metric.MeasurementOption)
	for _, name := range catalogue.Names() {
		for _, decision := range []string{"proceed", "warn", "stop", "error"} {
			labels[beforeSeries{name, decision}] = metric.WithAttributes(attribute.String("action", name), attribute.String("decision", decision))
		}
	}
	return &beforeMetrics{duration, labels}
}

func (m *beforeMetrics) record(ctx context.Context, action string, decision artapi.GateDecision, err error, elapsed time.Duration) {
	result := "proceed"
	switch {
	case err != nil:
		result = "error"
	case decision.Outcome == artapi.GateRefuse:
		result = "stop"
	case decision.Outcome == artapi.GateWarn:
		result = "warn"
	}
	if attrs := m.labels[beforeSeries{action, result}]; attrs != nil {
		m.duration.Record(ctx, elapsed.Seconds(), attrs)
	}
}
