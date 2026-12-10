package observe

import (
	"context"
	"fmt"
	"io"
	"sync"
	"time"

	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// ContentType is the wire format shared by the Artifactory and Distribution scrapes.
const ContentType = "text/plain; version=0.0.4; charset=utf-8"

// Options configures one runtime's telemetry.
type Options struct {
	Enabled         bool
	CollectInterval time.Duration
	// Now defaults to time.Now for formats with timestamps. P18 emits none.
	Now func() time.Time
}

// Telemetry owns the provider for one runtime and drains its store-backed callbacks at shutdown.
type Telemetry struct {
	meters   metric.MeterProvider
	reader   *sdkmetric.ManualReader
	provider *sdkmetric.MeterProvider
	interval time.Duration

	mu     sync.Mutex
	closed bool
	active sync.WaitGroup
}

// New creates an isolated provider. A disabled runtime never evaluates observable instruments.
func New(o Options) (*Telemetry, error) {
	t := &Telemetry{interval: o.CollectInterval, meters: noop.NewMeterProvider()}
	if o.Enabled {
		// The SDK manual reader defaults to cumulative temporality for every instrument.
		t.reader = sdkmetric.NewManualReader()
		t.provider = sdkmetric.NewMeterProvider(sdkmetric.WithReader(t.reader))
		t.meters = t.provider
	}
	return t, nil
}

// Enabled reports whether collection was enabled at startup.
func (t *Telemetry) Enabled() bool { return t.reader != nil }

// Meters supplies the provider on which platform and module instruments register.
func (t *Telemetry) Meters() metric.MeterProvider { return t.meters }

// CollectInterval gives background samplers their configured refresh period.
func (t *Telemetry) CollectInterval() time.Duration { return t.interval }

// WriteText collects once and writes the selected families. A nil filter includes all families.
func (t *Telemetry) WriteText(ctx context.Context, w io.Writer, keep func(string) bool) error {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return fmt.Errorf("collect telemetry: %w", sdkmetric.ErrReaderShutdown)
	}
	if !t.Enabled() {
		t.mu.Unlock()
		return nil
	}
	t.active.Add(1)
	t.mu.Unlock()

	var rm metricdata.ResourceMetrics
	err := func() error {
		defer t.active.Done()
		return t.reader.Collect(ctx, &rm)
	}()
	if err != nil {
		return fmt.Errorf("collect telemetry: %w", err)
	}
	return writeFamilies(w, rm, keep)
}

// Shutdown waits for collections admitted before the shutdown so their callbacks
// finish reading the store before the runtime closes it.
func (t *Telemetry) Shutdown(ctx context.Context) error {
	t.mu.Lock()
	t.closed = true
	t.mu.Unlock()
	t.active.Wait()
	if t.provider != nil {
		if err := t.provider.Shutdown(ctx); err != nil {
			return fmt.Errorf("shut down telemetry: %w", err)
		}
	}
	return nil
}
