package app

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/metric"

	"github.com/weaveplatform/artifactweave/internal/platform/observe"
	"github.com/weaveplatform/artifactweave/internal/platform/observe/observetest"
)

const (
	distributionMetricsPath       = "/distribution/api/v1/metrics"
	distributionArtifactHistogram = "jfds_number_of_artifacts_in_release_bundle_version"
)

func checkDistributionMetricsAnswer(t *testing.T, rec *httptest.ResponseRecorder, status int) {
	t.Helper()
	wantStatus(t, rec, status)
	if status != http.StatusOK {
		wantDistributionEnvelope(t, rec, status)
		return
	}
	if got := rec.Header().Get("Content-Type"); got != observe.ContentType {
		t.Fatalf("Content-Type = %q, want %q", got, observe.ContentType)
	}
}

func TestAccDistributionMetricsDisabled(t *testing.T) {
	_, h := testMetricsRouter(t, false, false)
	rec := do(t, h, http.MethodGet, distributionMetricsPath, basic("admin", "metrics-fixture-password"), "")
	checkDistributionMetricsAnswer(t, rec, http.StatusOK)
	if rec.Body.Len() != 0 {
		t.Fatalf("disabled body %q", rec.Body)
	}
	checkDistributionMetricsAnswer(t, do(t, h, http.MethodGet, distributionMetricsPath, nil, ""), http.StatusUnauthorized)
}

func TestAccDistributionMetricsCollectionFailure(t *testing.T) {
	rt, h := testMetricsRouter(t, true, false)
	unavailable := errors.New("fixture reader unavailable")
	_, err := rt.Telemetry.Meters().Meter("fixture").Int64ObservableGauge("jfds_unavailable_fixture",
		metric.WithInt64Callback(func(context.Context, metric.Int64Observer) error { return unavailable }))
	if err != nil {
		t.Fatal(err)
	}
	rec := do(t, h, http.MethodGet, distributionMetricsPath, basic("admin", "metrics-fixture-password"), "")
	checkDistributionMetricsAnswer(t, rec, http.StatusInternalServerError)
	if strings.Contains(rec.Body.String(), "# TYPE") || strings.Contains(rec.Body.String(), "fixture reader unavailable") {
		t.Fatalf("partial scrape or internal cause: %s", rec.Body)
	}
}

func signedMetricsBundle(t *testing.T, h http.Handler) {
	t.Helper()
	headers := basic("admin", "metrics-fixture-password")
	headers["Content-Type"] = "application/json"
	CreateSignedMetricsBundle(t, func(method, path, body string) int { return do(t, h, method, path, headers, body).Code })
}

// CreateSignedMetricsBundle exercises the same production write routes in the
// in-process exposition test and the source-to-edge acceptance test.
func CreateSignedMetricsBundle(t *testing.T, call func(method, path, body string) int) {
	t.Helper()
	for _, r := range []struct {
		method, path, body string
		want               int
	}{
		{http.MethodPut, "/artifactory/api/repositories/libs-local", `{"rclass":"local","packageType":"generic"}`, http.StatusOK},
		{http.MethodPut, "/artifactory/libs-local/metrics.bin", "metrics content", http.StatusCreated},
		{http.MethodPost, pgpKeysRoute, pgpKeyBody("metrics", false), http.StatusOK},
		{http.MethodPost, bundlesRoute, bundleBody("metrics", "1", "metrics.bin", ""), http.StatusCreated},
		{http.MethodPost, bundlesRoute + "/metrics/1/sign", "", http.StatusOK},
	} {
		if status := call(r.method, r.path, r.body); status != r.want {
			t.Fatalf("%s %s: status %d, want %d", r.method, r.path, status, r.want)
		}
	}
}

func scrapeDistribution(t *testing.T, h http.Handler) observetest.Families {
	t.Helper()
	rec := do(t, h, http.MethodGet, distributionMetricsPath, basic("admin", "metrics-fixture-password"), "")
	checkDistributionMetricsAnswer(t, rec, http.StatusOK)
	f := observetest.Parse(t, rec.Body.String())
	if len(f.Names()) == 0 {
		t.Fatal("empty enabled Distribution scrape")
	}
	for _, name := range f.Names() {
		if !strings.HasPrefix(name, "jfds_") {
			t.Errorf("non-Distribution family %s", name)
		}
	}
	if unknown := observe.CheckLabels(f); len(unknown) > 0 {
		t.Errorf("unbounded labels %v", unknown)
	}
	return f
}

func assertDistributionFamiliesAreListed(t *testing.T) {
	t.Helper()
	_, h := testMetricsRouter(t, true, false)
	signedMetricsBundle(t, h)
	f := scrapeDistribution(t, h)
	assertJFrogFamiliesAreListed(t, f, "OBS-07")
	if got := len(f.Names()); got != 10 {
		t.Errorf("Distribution exposed %d families, want all ten supported families: %v", got, f.Names())
	}
	assertDistributionArtifactBuckets(t, f)
	assertUnsupportedDistributionFamiliesAbsent(t, f)
	for _, name := range []string{
		"jfds_total_number_of_release_bundles_total",
		"jfds_number_of_signed_release_bundle_versions_total",
		"jfds_number_of_artifactory_queries_total",
		"jfds_number_of_artifacts_in_release_bundle_version_max",
	} {
		assertDistributionValue(t, f, name, 1)
	}
	assertDistributionValue(t, f, "jfds_size_of_release_bundle_versions_in_bytes_total", float64(len("metrics content")))
	wantStatus(t, do(t, h, http.MethodDelete, bundlesRoute+"/metrics/1", basic("admin", "metrics-fixture-password"), ""), http.StatusNoContent)
	f = scrapeDistribution(t, h)
	assertDistributionValue(t, f, "jfds_number_of_deleted_release_bundle_versions_total", 1)
	assertDistributionValue(t, f, "jfds_total_number_of_release_bundles_total", 1)
	assertDistributionValue(t, f, "jfds_size_of_release_bundle_versions_in_bytes_total", float64(len("metrics content")))
	t.Log("one signed version filled all documented histogram buckets; deletion preserved creation and signed-byte totals")
}

func assertDistributionValue(t *testing.T, f observetest.Families, name string, want float64) {
	t.Helper()
	if got, ok := f.Value(name, nil); !ok || got != want {
		t.Errorf("%s = %v (present=%t), want %v", name, got, ok, want)
	}
}

func assertDistributionArtifactBuckets(t *testing.T, f observetest.Families) {
	t.Helper()
	if got := f.Type(distributionArtifactHistogram); got != "histogram" {
		t.Fatalf("artifact family type = %q, want histogram", got)
	}
	bounds := []string{"+Inf", "10", "100", "1000", "10000", "50", "500", "5000", "50000"}
	if labels, values := f.Labels(), f.LabelValues(); !slices.Equal(labels, []string{"le"}) || !slices.Equal(values, bounds) {
		t.Errorf("Distribution labels = %v, values = %v, want only le with %v", labels, values, bounds)
	}
	for _, bound := range bounds {
		if count, ok := f.Value(distributionArtifactHistogram+"_bucket", map[string]string{"le": bound}); !ok || count != 1 {
			t.Errorf("artifact bucket le=%q: count=%v, present=%t, want 1", bound, count, ok)
		}
	}
}

func assertUnsupportedDistributionFamiliesAbsent(t *testing.T, f observetest.Families) {
	t.Helper()
	for _, name := range f.Names() {
		if strings.Contains(name, "_v2") || strings.Contains(name, "xray_scan") ||
			name == "jfds_number_of_created_release_bundle_versions_total" ||
			name == "jfds_number_of_distributions_per_status_total" {
			t.Errorf("unsupported Distribution family %s", name)
		}
	}
}
