package artifacts

import (
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"

	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote"
)

func (m *Module) registerRemoteMetrics() {
	if _, disabled := m.meters.(noop.MeterProvider); disabled {
		return
	}
	meter := m.meters.Meter("github.com/weaveplatform/artifactweave/internal/artifacts")
	// OBS-05: upstream HTTP exchanges.
	requests, err := meter.Int64Counter("artifactweave.upstream.requests", metric.WithDescription("Upstream HTTP exchanges"))
	if err != nil {
		panic(err)
	}
	duration, err := meter.Float64Histogram("artifactweave.upstream.request.duration",
		metric.WithDescription("Time to upstream response headers or failure"), metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(0.005, 0.025, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 300))
	if err != nil {
		panic(err)
	}
	active, err := meter.Int64UpDownCounter("artifactweave.upstream.active_requests", metric.WithDescription("Upstream requests awaiting headers"))
	if err != nil {
		panic(err)
	}

	// OBS-05: remote cache.
	reads, err := meter.Int64Counter("artifactweave.remote.cache.reads", metric.WithDescription("Completed remote cache reads"))
	if err != nil {
		panic(err)
	}

	// OBS-05: assumed-offline circuit.
	transitions, err := meter.Int64Counter("artifactweave.remote.offline.transitions", metric.WithDescription("Remote circuit transitions"))
	if err != nil {
		panic(err)
	}
	recorder := &remote.Recorder{Requests: requests, Duration: duration, Active: active, Reads: reads, Transitions: transitions}
	_, err = meter.Int64ObservableGauge("artifactweave.remote.offline", metric.WithDescription("Repository is assumed offline"), metric.WithInt64Callback(recorder.ObserveOffline))
	if err != nil {
		panic(err)
	}
	m.remoteHTTP.Recorder = recorder
	m.registryHTTP.Recorder = recorder
}
