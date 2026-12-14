package workers

import (
	"context"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"

	"github.com/weaveplatform/artifactweave/internal/workers/core/execute"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
)

type savedCounts struct{ enabled, disabled, blocked int64 }

type savedSampler struct {
	last   atomic.Pointer[savedCounts]
	cancel context.CancelFunc
	done   chan struct{}
}

// StartMetrics takes the first sample before serving scrapes. The runtime calls it
// once after successful startup, so a failed startup cannot leak a sampler.
func (m *Module) StartMetrics(ctx context.Context, interval time.Duration) {
	if _, disabled := m.deps.Meters.(noop.MeterProvider); disabled || interval <= 0 || m.sampler != nil {
		return
	}
	meter := m.deps.Meters.Meter(execute.MeterName)
	saved, err := meter.Int64ObservableGauge("artifactweave.workers.saved", metric.WithDescription("Saved workers by state"))
	if err != nil {
		panic(err)
	}
	total, err := meter.Int64ObservableGauge("jfwks_workers_count_total", metric.WithDescription("Saved worker definitions"))
	if err != nil {
		panic(err)
	}
	s := &savedSampler{done: make(chan struct{})}
	_, err = meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		if c := s.last.Load(); c != nil {
			o.ObserveInt64(saved, c.enabled, metric.WithAttributes(attribute.String("state", "enabled")))
			o.ObserveInt64(saved, c.disabled, metric.WithAttributes(attribute.String("state", "disabled")))
			o.ObserveInt64(saved, c.blocked, metric.WithAttributes(attribute.String("state", "blocked")))
			o.ObserveInt64(total, c.enabled+c.disabled+c.blocked)
		}
		return nil
	}, saved, total)
	if err != nil {
		panic(err)
	}
	ctx, s.cancel = context.WithCancel(ctx)
	m.sampler = s
	m.sampleWorkers(ctx)
	go func() {
		defer close(s.done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				m.sampleWorkers(ctx)
			}
		}
	}()
}

func (m *Module) sampleWorkers(ctx context.Context) {
	list, err := m.deps.Store.Workers().List(ctx, port.WorkerFilter{})
	if err != nil {
		if ctx.Err() == nil {
			m.deps.Log.WarnContext(ctx, "cannot sample saved workers", "error", err)
		}
		return
	}
	now := time.Now()
	c := &savedCounts{}
	for _, w := range list {
		switch {
		case !w.Enabled:
			c.disabled++
		case w.Blocked(now):
			c.blocked++
		default:
			c.enabled++
		}
	}
	m.sampler.last.Store(c)
}
