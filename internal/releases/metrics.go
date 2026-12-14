package releases

import (
	"context"
	"fmt"
	"sync/atomic"

	"go.opentelemetry.io/otel/metric"

	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

const releaseMeterScope = "github.com/weaveplatform/artifactweave/internal/releases"

type releaseMetrics struct {
	bundles, signed, deleted, bytes, queries, properties, mappings, requests metric.Int64Counter
	artifacts                                                                metric.Int64Histogram
	maxArtifacts                                                             atomic.Int64
}

func newReleaseMetrics(ctx context.Context, provider metric.MeterProvider) (*releaseMetrics, error) {
	meter := provider.Meter(releaseMeterScope)
	m := new(releaseMetrics)
	for _, spec := range []struct {
		dest       *metric.Int64Counter
		name, help string
	}{
		{&m.bundles, "jfds_total_number_of_release_bundles_total", "Release bundles created."},
		{&m.signed, "jfds_number_of_signed_release_bundle_versions_total", "Release bundle versions signed."},
		{&m.deleted, "jfds_number_of_deleted_release_bundle_versions_total", "Source release bundle versions deleted."},
		{&m.bytes, "jfds_size_of_release_bundle_versions_in_bytes_total", "Artifact bytes in signed release bundle versions."},
		{&m.queries, "jfds_number_of_artifactory_queries_total", "AQL queries used to create release bundle versions."},
		{&m.properties, "jfds_number_of_queries_with_additional_properties_total", "Creation queries that add properties."},
		{&m.mappings, "jfds_number_of_queries_with_path_mapping_total", "Creation queries that map paths."},
		{&m.requests, "jfds_total_number_of_distribution_requests_total", "Distribution requests that created a tracker."},
	} {
		counter, err := meter.Int64Counter(spec.name, metric.WithDescription(spec.help))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", spec.name, err)
		}
		counter.Add(ctx, 0)
		*spec.dest = counter
	}
	var err error
	m.artifacts, err = meter.Int64Histogram("jfds_number_of_artifacts_in_release_bundle_version",
		metric.WithDescription("Artifacts per created release bundle version."),
		metric.WithExplicitBucketBoundaries(10, 50, 100, 500, 1000, 5000, 10000, 50000))
	if err != nil {
		return nil, fmt.Errorf("release bundle artifact histogram: %w", err)
	}
	_, err = meter.Int64ObservableGauge("jfds_number_of_artifacts_in_release_bundle_version_max",
		metric.WithDescription("Most artifacts in a created release bundle version."),
		metric.WithInt64Callback(func(_ context.Context, observer metric.Int64Observer) error {
			observer.Observe(m.maxArtifacts.Load())
			return nil
		}))
	if err != nil {
		return nil, fmt.Errorf("maximum release bundle artifacts: %w", err)
	}
	return m, nil
}

func (m *releaseMetrics) Created(ctx context.Context, spec model.BundleSpec, artifacts int, first bool) {
	if first {
		m.bundles.Add(ctx, 1)
	}
	var mappings, properties int64
	for _, query := range spec.Queries {
		if len(query.Mappings) > 0 {
			mappings++
		}
		if len(query.AddedProps) > 0 {
			properties++
		}
	}
	m.queries.Add(ctx, int64(len(spec.Queries)))
	m.properties.Add(ctx, properties)
	m.mappings.Add(ctx, mappings)
	n := int64(artifacts)
	m.artifacts.Record(ctx, n)
	for old := m.maxArtifacts.Load(); old < n && !m.maxArtifacts.CompareAndSwap(old, n); old = m.maxArtifacts.Load() {
	}
}

func (m *releaseMetrics) Signed(ctx context.Context, arts []model.BundleArtifact) {
	var size int64
	for _, a := range arts {
		size += a.Size
	}
	m.bytes.Add(ctx, size)
	m.signed.Add(ctx, 1)
}

func (m *releaseMetrics) Deleted(ctx context.Context)   { m.deleted.Add(ctx, 1) }
func (m *releaseMetrics) requested(ctx context.Context) { m.requests.Add(ctx, 1) }
