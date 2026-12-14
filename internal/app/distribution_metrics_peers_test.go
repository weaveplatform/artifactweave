package app_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/app"
	"github.com/weaveplatform/artifactweave/internal/platform/observe/observetest"
	"github.com/weaveplatform/artifactweave/test/peers"
)

func TestAccDistributionMetricsInstance(t *testing.T) { peers.RunInstance(t) }

func TestAccDistributionMetricsServed(t *testing.T) {
	t.Run("distribution", func(t *testing.T) {
		cluster := peers.Start(t, peers.Options{Instances: 2, Driver: peers.SQLite, InstanceTest: "TestAccDistributionMetricsInstance", Distribution: func(i int) map[string]any {
			if i == 1 {
				return map[string]any{"edge_role": true, "site_name": "metrics-edge"}
			}
			return nil
		}})
		src, edge := cluster.Instances[0], cluster.Instances[1]
		cluster.PairDistribution(0, 1)
		app.CreateSignedMetricsBundle(t, func(method, path, body string) int { code, _ := src.Do(t, method, path, body); return code })
		request := func(site *peers.Instance, method, path, body string, want int) string {
			t.Helper()
			code, answer := site.Do(t, method, path, body)
			if code != want {
				t.Fatalf("%s %s on %s: %d, want %d", method, path, site.Name, code, want)
			}
			return answer
		}
		request(src, http.MethodPost, "/distribution/api/v1/keys/pgp/propagate?alias=metrics", "", http.StatusOK)
		request(
			src,
			http.MethodPost,
			"/distribution/api/v1/distribution/metrics/1",
			`{"auto_create_missing_repositories":true,"distribution_rules":[{"site_name":"metrics-edge"}]}`,
			http.StatusAccepted,
		)
		const tracker = "/distribution/api/v1/release_bundle/metrics/1/distribution"
		deadline := time.Now().Add(time.Minute)
		for {
			answer := request(src, http.MethodGet, tracker, "", http.StatusOK)
			var trackers []struct{ Status string }
			if err := json.Unmarshal([]byte(answer), &trackers); err != nil || len(trackers) != 1 {
				t.Fatalf("tracker %s: %v", answer, err)
			}
			if trackers[0].Status == "Completed" {
				break
			}
			if trackers[0].Status == "Failed" || time.Now().After(deadline) {
				t.Fatalf("distribution did not complete: %s", answer)
			}
			time.Sleep(100 * time.Millisecond)
		}
		if got := request(edge, http.MethodGet, "/artifactory/libs-local/metrics.bin", "", http.StatusOK); got != "metrics content" {
			t.Fatalf("edge content %q", got)
		}
		for _, test := range []struct {
			site     *peers.Instance
			requests float64
		}{{src, 1}, {edge, 0}} {
			body := request(test.site, http.MethodGet, "/distribution/api/v1/metrics", "", http.StatusOK)
			f := observetest.Parse(t, body)
			if got, ok := f.Value("jfds_total_number_of_distribution_requests_total", nil); !ok || got != test.requests {
				t.Errorf("%s: requests = %v (present %t), want %v", test.site.Name, got, ok, test.requests)
			}
			if f.Has("jfds_number_of_distributions_per_status_total") {
				t.Errorf("%s exposes the unsupported per-status counter", test.site.Name)
			}
		}
		t.Log("tracker completed, edge content matched, and the source and edge reported 1 and 0 requests")
	})
}
