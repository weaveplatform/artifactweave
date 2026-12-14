package app

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/upstream/fakeupstream"
	"github.com/weaveplatform/artifactweave/internal/platform/observe/observetest"
)

func metricsUpstream(t *testing.T) *fakeupstream.Server {
	t.Helper()
	up := fakeupstream.New(t, fakeupstream.Options{})
	up.Set("/fixture.bin", fakeupstream.Resource{Body: []byte("cached bytes")})
	return up
}

const metricsRemotePath = "/artifactory/metrics-remote/fixture.bin"

func readMetricsRemote(t *testing.T, h http.Handler, up *fakeupstream.Server, bypass bool) {
	t.Helper()
	headers := basic("admin", "metrics-fixture-password")
	headers["Content-Type"] = "application/json"
	body := fmt.Sprintf(`{"rclass":"remote","packageType":"generic","url":%q,"bypassHeadRequests":%t}`, up.URL, bypass)
	if rec := do(t, h, http.MethodPut, "/artifactory/api/repositories/metrics-remote", headers, body); rec.Code != http.StatusOK {
		t.Fatalf("create remote: %d %s", rec.Code, rec.Body)
	}
	getMetricsRemote(t, h)
}

func getMetricsRemote(t *testing.T, h http.Handler) {
	t.Helper()
	rec := do(t, h, http.MethodGet, metricsRemotePath, basic("admin", "metrics-fixture-password"), "")
	if rec.Code != http.StatusOK || rec.Body.String() != "cached bytes" {
		t.Fatalf("remote read: %d %s", rec.Code, rec.Body)
	}
}

func TestAccMetricsRemoteRead(t *testing.T) {
	for _, tc := range []struct {
		name   string
		bypass bool
		heads  int
	}{
		{"single GET", true, 0}, {"HEAD and GET", false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			up := metricsUpstream(t)
			_, h := testMetricsRouter(t, true, false, up.URL)
			readMetricsRemote(t, h, up, tc.bypass)
			for hits := range 2 {
				if hits == 1 {
					getMetricsRemote(t, h)
				}
				if up.Count("HEAD", "/fixture.bin") != tc.heads || up.Count("GET", "/fixture.bin") != 1 || up.Count("", "") != tc.heads+1 {
					t.Fatalf("read %d upstream: %v", hits+1, up.Requests())
				}
				rec := do(t, h, http.MethodGet, metricsPath, basic("admin", "metrics-fixture-password"), "")
				checkMetricsAnswer(t, rec, http.StatusOK)
				f := observetest.Parse(t, rec.Body.String())
				check := func(name, label, value string, want int) {
					t.Helper()
					labels := map[string]string{"repo": "metrics-remote"}
					if label != "" {
						labels[label] = value
					}
					v, ok := f.Value("artifactweave_"+name, labels)
					if (!ok && want > 0) || v != float64(want) {
						t.Errorf("%s %v: %v (present %t), want %d", name, labels, v, ok, want)
					}
				}
				check("upstream_requests_total", "outcome", "2xx", tc.heads+1)
				check("upstream_request_duration_seconds_count", "", "", tc.heads+1)
				check("remote_cache_reads_total", "result", "miss", 1)
				check("remote_cache_reads_total", "result", "hit", hits)
				for _, result := range []string{"negative_hit", "stale", "error"} {
					check("remote_cache_reads_total", "result", result, 0)
				}
			}
		})
	}
}

func TestUnitJFrogFamiliesAreListed(t *testing.T) {
	t.Run("OBS-05", assertRemoteFamiliesAreListed)
}

func assertRemoteFamiliesAreListed(t *testing.T) {
	t.Helper()
	up := metricsUpstream(t)
	rt, h := testMetricsRouter(t, true, false, up.URL)
	readMetricsRemote(t, h, up, false)
	var text strings.Builder
	if err := rt.Telemetry.WriteText(t.Context(), &text, nil); err != nil {
		t.Fatal(err)
	}
	f := observetest.Parse(t, text.String())
	for _, name := range []string{"artifactweave_upstream_requests_total", "artifactweave_remote_cache_reads_total", "artifactweave_blob_operations_total"} {
		if !f.Has(name) {
			t.Errorf("guard fixture missing %s: %v", name, f.Names())
		}
	}
	assertJFrogFamiliesAreListed(t, f, "OBS-05")
}
