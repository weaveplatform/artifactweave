package app

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	workergen "github.com/weaveplatform/artifactweave/internal/platform/gen/worker"
	"github.com/weaveplatform/artifactweave/internal/platform/observe/observetest"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
	"github.com/weaveplatform/artifactweave/internal/workers"
	"github.com/weaveplatform/artifactweave/internal/workers/adapters/sandbox"
	workersapi "github.com/weaveplatform/artifactweave/internal/workers/api"
	wschedule "github.com/weaveplatform/artifactweave/internal/workers/core/schedule"
)

func deployWithWorker(t *testing.T, h http.Handler) {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"key": "metrics-guard", "action": "BEFORE_UPLOAD", "enabled": true, "sourceCode": uploadGuardSource,
		"filterCriteria": map[string]any{"artifactFilterCriteria": map[string]any{"repoKeys": []string{"metrics-local"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	headers := basic("admin", "metrics-fixture-password")
	headers["Content-Type"] = "application/json"
	wantStatus(t, do(t, h, http.MethodPost, "/worker/api/v1/workers", headers, string(body)), http.StatusCreated)
	wantStatus(t, do(t, h, http.MethodPut, "/artifactory/metrics-local/allowed.txt", headers, "example"), http.StatusCreated)
}

func workerScrape(t *testing.T, h http.Handler) observetest.Families {
	t.Helper()
	rec := do(t, h, http.MethodGet, metricsPath, basic("admin", "metrics-fixture-password"), "")
	checkMetricsAnswer(t, rec, http.StatusOK)
	return observetest.Parse(t, rec.Body.String())
}

func TestAccMetricsBeforeAction(t *testing.T) {
	rt, h := testMetricsRouter(t, true, false)
	exerciseMetrics(t, rt, h)
	deployWithWorker(t, h)
	headers := basic("admin", "metrics-fixture-password")
	wantStatus(t, do(t, h, http.MethodPut, "/artifactory/metrics-local/denied.secret", headers, "example"), http.StatusForbidden)
	f := workerScrape(t, h)
	for _, decision := range []string{"proceed", "stop"} {
		labels := map[string]string{"action": "BEFORE_UPLOAD", "decision": decision}
		f.CheckValue(t, "artifactweave_workers_before_action_duration_seconds_count", labels, 1)
		if sum, ok := f.Value("artifactweave_workers_before_action_duration_seconds_sum", labels); !ok || sum <= 0 {
			t.Errorf("%s gate duration = %g", decision, sum)
		}
	}
	worker := map[string]string{"worker": "metrics-guard"}
	if _, ok := f.Value("artifactweave_workers_execution_peak_heap_bytes", worker); !ok {
		t.Error("missing peak heap")
	}
	wantStatus(t, do(t, h, http.MethodDelete, "/worker/api/v1/workers/metrics-guard", headers, ""), http.StatusNoContent)
	if _, ok := workerScrape(t, h).Value("artifactweave_workers_execution_peak_heap_bytes", worker); ok {
		t.Error("deleted worker still present")
	}
}

func exerciseWorkerMetrics(t *testing.T, rt *Runtime, h http.Handler, clock *scheduleClock) {
	t.Helper()
	deployWithWorker(t, h)
	// A nested deploy from the worker itself exercises the chain skip.
	nested := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r.WithContext(workersapi.WithChain(r.Context(), workersapi.Chain{"metrics-guard"})))
	})
	wantStatus(t, do(t, nested, http.MethodPut, "/artifactory/metrics-local/nested.txt", basic("admin", "metrics-fixture-password"), "nested"), http.StatusCreated)
	// A script failure is a completed schedule dispatch and a failed execution.
	if _, err := rt.modules.workers.HTTP().CreateWorker(adminContext(t), workergen.CreateWorkerRequestObject{
		Body: scheduledWorker(t, "metrics-tick", "* * * * *", false, true),
	}); err != nil {
		t.Fatal(err)
	}
	clock.Set(scheduleStart.Add(30 * time.Second))
	settle(t, rt, clock)
	f := workerScrape(t, h)
	f.CheckValue(t, "artifactweave_schedule_fires_total", map[string]string{"kind": wschedule.Kind}, 1)
	f.CheckValue(t, "artifactweave_schedule_runs_total", map[string]string{"kind": wschedule.Kind, "outcome": "completed"}, 1)
	f.CheckValue(t, "artifactweave_workers_executions_total", map[string]string{
		"worker": "metrics-tick", "action": "SCHEDULED_EVENT", "trigger": "scheduled", "outcome": "script_error",
	}, 1)
	f.CheckValue(t, "artifactweave_workers_skipped_total", map[string]string{"action": "BEFORE_UPLOAD", "reason": "chain"}, 1)
}

func TestUnitJFrogFamiliesAreListed(t *testing.T) {
	t.Run("OBS-06", assertWorkerFamiliesAreListed)
}

func assertWorkerFamiliesAreListed(t *testing.T) {
	// A view sees registrations even when a counter has no samples yet.
	registered := make(map[string]bool)
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(sdkmetric.NewManualReader()),
		sdkmetric.WithView(func(i sdkmetric.Instrument) (sdkmetric.Stream, bool) {
			registered[i.Name] = true
			return sdkmetric.Stream{}, false
		}))
	defer func() {
		if err := provider.Shutdown(t.Context()); err != nil {
			t.Error(err)
		}
	}()
	m, err := workers.New(workers.Deps{
		Store: inmem.New(), Compiler: sandbox.NewTranspiler(0), Sandbox: testPool(), Meters: provider,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	m.StartMetrics(t.Context(), time.Minute)
	checkJFrogRows(t, registered, "jfwks_", "OBS-06")
}

func checkJFrogRows(t *testing.T, registered map[string]bool, prefix, ticket string) {
	t.Helper()
	report := repopath.Read(t, "docs/research/41-open-metrics-7x.md")
	rows := make(map[string]string)
	for line := range strings.Lines(string(report)) {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "| `") || !strings.HasSuffix(line, "|") {
			continue
		}
		cells := strings.Split(line, "|")
		if len(cells) < 4 {
			continue
		}
		name := strings.Trim(strings.TrimSpace(cells[1]), "`")
		rows[name] = strings.TrimSpace(cells[len(cells)-2])
	}
	seen := false
	for name := range registered {
		for _, known := range []string{"jfrt_", "jfsh_", "app_", "jfwks_", "jfds_"} {
			if strings.HasPrefix(name, known) && rows[name] == "" {
				t.Errorf("registered %s without a research 41 row", name)
			}
		}
		if strings.HasPrefix(name, prefix) {
			seen = true
			if rows[name] != ticket {
				t.Errorf("%s belongs to %q, want %s", name, rows[name], ticket)
			}
		}
	}
	if !seen {
		t.Errorf("no %s families exercised", prefix)
	}
	for name, owner := range rows {
		if owner == ticket && strings.HasPrefix(name, prefix) && !registered[name] {
			t.Errorf("missing %s family %s", ticket, name)
		}
	}
}
