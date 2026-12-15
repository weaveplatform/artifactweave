package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/access/core/token"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/observe"
	"github.com/weaveplatform/artifactweave/internal/platform/observe/observetest"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
)

const metricsPath = "/artifactory/api/v1/metrics"

func metricsStatusRows() []statusCase {
	const route = "GET " + metricsPath
	return []statusCase{
		{route, metricsPath, "", "", 401},
		{route, metricsPath, "user", "", 403},
		{route, metricsPath, "tok-storage", "", 403},
		{route, metricsPath, "tok-metrics", "", 200},
		{route, metricsPath, "admin", "", 200},
	}
}

func seedMetricsTokens(t *testing.T, tokens *token.Service, secrets statusSecrets) {
	t.Helper()
	for name, area := range map[string]string{"tok-storage": "info/storage", "tok-metrics": "metrics"} {
		scope, err := kernel.ParseScope("system:" + area + ":r")
		if err != nil {
			t.Fatal(err)
		}
		hour := time.Hour
		issued, err := tokens.Issue(t.Context(), token.Request{Username: "user", Scope: scope, ExpiresIn: &hour, ByAdmin: true})
		if err != nil {
			t.Fatal(err)
		}
		secrets[name+"-access"] = issued.AccessToken
	}
}

func checkMetricsAnswer(t *testing.T, rec *httptest.ResponseRecorder, status int) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("scrape returned %d, want %d: %s", rec.Code, status, rec.Body)
	}
	if status == http.StatusOK {
		if v := rec.Header().Get("Content-Type"); v != observe.ContentType {
			t.Fatalf("Content-Type %q", v)
		}
		return
	}
	var envelope struct {
		Errors []struct {
			Status  int
			Message string
		}
	}
	message := kernel.ErrForbidden.Message
	if status == http.StatusUnauthorized {
		message = kernel.ErrUnauthenticated.Message
	}
	if !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") || json.Unmarshal(rec.Body.Bytes(), &envelope) != nil || len(envelope.Errors) != 1 ||
		envelope.Errors[0].Status != status ||
		envelope.Errors[0].Message != message {
		t.Fatalf("unexpected %d envelope: %v %s", status, rec.Header(), rec.Body)
	}
}

func testMetricsRouter(t *testing.T, enabled, postgres bool, origins ...string) (*Runtime, http.Handler) {
	t.Helper()
	return metricsRouterWithClock(t, enabled, postgres, nil, origins...)
}

func metricsRouterWithClock(t *testing.T, enabled, postgres bool, clock *scheduleClock, origins ...string) (*Runtime, http.Handler) {
	t.Helper()
	cfg := testConfig(t)
	cfg.Metrics.Enabled = enabled
	cfg.Remote.AllowedPrivateOrigins = origins
	cfg.Metrics.CollectInterval = time.Second
	cfg.Bootstrap.AdminPassword = "metrics-fixture-password"
	if postgres {
		cfg.Database.Driver, cfg.Database.DSN = "postgres", sqltest.ScratchDSN(t, sqltest.PostgresDSN(t))
	}
	var rt *Runtime
	if clock == nil {
		rt, _ = cleanupRuntime(t, cfg)
	} else {
		rt = openScheduleInstance(t, cfg, clock).rt
	}
	return rt, metricsRouter(rt)
}

func metricsRouter(rt *Runtime) http.Handler {
	return NewRouter(
		RouterConfig{
			Store:         rt.Store,
			Blobs:         rt.Blobs,
			Auth:          rt.Auth,
			Access:        rt.modules.access.API(),
			Tokens:        rt.Tokens,
			Work:          rt.Work,
			Logger:        rt.Logging.Logger("test"),
			Metrics:       rt.modules.operations.HTTP(),
			Releases:      rt.modules.releases,
			Workers:       rt.modules.workers,
			Gate:          rt.Artifacts.Gate(),
			Meters:        rt.Telemetry.Meters(),
			RemoteSources: rt.modules.artifacts.RemoteSources(),
			RemoteHTTP:    rt.modules.artifacts.RemoteHTTP(),
			GC:            rt.Artifacts.GC(),
			GCOnPass:      rt.gcOnPass,
			BlobLocation:  rt.location,
		},
	)
}

// A completed item exercises the run counter, and a pending item supplies the age gauge.
func exerciseMetrics(t *testing.T, rt *Runtime, h http.Handler) {
	t.Helper()
	const kind = "metrics-fixture"
	if err := rt.Work.HandleEvery(kind, time.Hour, func(context.Context, work.WorkItem) error { return nil }); err != nil {
		t.Fatal(err)
	}
	enqueue := func(key string) {
		t.Helper()
		if err := rt.Store.Tx(t.Context(), func(ctx context.Context) error { return rt.Work.Enqueue(ctx, kind, key, nil) }); err != nil {
			t.Fatal(err)
		}
	}
	enqueue("complete")
	if n, err := rt.Work.RunDue(t.Context(), kind); err != nil || n != 1 {
		t.Fatalf("work completed %d: %v", n, err)
	}
	enqueue("pending")
	headers := basic("admin", "metrics-fixture-password")
	headers["Content-Type"] = "application/json"
	for _, row := range []struct {
		method, path, body string
		status             int
	}{
		{http.MethodPut, "/artifactory/api/repositories/metrics-local", `{"rclass":"local","packageType":"generic"}`, 200},
		{http.MethodPut, "/artifactory/metrics-local/fixture.txt", "example", 201},
		{http.MethodGet, "/artifactory/metrics-local/fixture.txt", "", 200},
		{http.MethodGet, "/artifactory/api/system/ping", "", 200},
	} {
		rec := do(t, h, row.method, row.path, headers, row.body)
		if rec.Code != row.status {
			t.Fatalf("%s %s: %d %s", row.method, row.path, rec.Code, rec.Body)
		}
	}
}

func TestAccMetricsServed(t *testing.T) {
	rt, h := testMetricsRouter(t, true, false)
	t.Run("families", func(t *testing.T) {
		exerciseMetrics(t, rt, h)
		gauge, err := rt.Telemetry.Meters().Meter("distribution-fixture").Int64Gauge("jfds_fixture")
		if err != nil {
			t.Fatal(err)
		}
		gauge.Record(t.Context(), 1)
		rec := do(t, h, http.MethodGet, metricsPath, basic("admin", "metrics-fixture-password"), "")
		checkMetricsAnswer(t, rec, http.StatusOK)
		f := observetest.Parse(t, rec.Body.String())
		if f.Has("jfds_fixture") || !f.Has("artifactweave_work_runs_total") || !f.Has("artifactweave_work_items") || !f.Has("artifactweave_work_oldest_pending_seconds") {
			t.Fatal(f.Names())
		}
	})
}

func TestAccMetricsDisabled(t *testing.T) {
	rt, h := testMetricsRouter(t, false, false)
	if rt.usageSampler != nil {
		t.Fatal("disabled metrics started a storage sampler")
	}
	rec := do(t, h, http.MethodGet, metricsPath, basic("admin", "metrics-fixture-password"), "")
	checkMetricsAnswer(t, rec, http.StatusOK)
	if rec.Body.Len() != 0 {
		t.Fatalf("disabled body: %q", rec.Body)
	}
	checkMetricsAnswer(t, do(t, h, http.MethodGet, metricsPath, nil, ""), http.StatusUnauthorized)
}

func waitForStorageMetrics(t *testing.T, rt *Runtime) {
	t.Helper()
	waitMetricsFixture(t, func() bool {
		snapshot, _, ok := rt.usageSampler.Latest()
		return ok && snapshot.ArtifactsCount > 0
	})
}

func TestAccMetricsExposition(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			up := metricsUpstream(t)
			clock := &scheduleClock{now: scheduleStart}
			rt, h := metricsRouterWithClock(t, true, driver == "postgres", clock, up.URL)
			readMetricsRemote(t, h, up, false)
			exerciseMetrics(t, rt, h)
			exerciseWorkerMetrics(t, rt, h, clock)
			signedMetricsBundle(t, h)
			dist := scrapeDistribution(t, h)
			assertDistributionArtifactBuckets(t, dist)
			assertUnsupportedDistributionFamiliesAbsent(t, dist)
			runMetricsGC(t, h)
			waitForStorageMetrics(t, rt)
			rec := do(t, h, http.MethodGet, metricsPath, basic("admin", "metrics-fixture-password"), "")
			checkMetricsAnswer(t, rec, http.StatusOK)
			f := observetest.Parse(t, rec.Body.String())
			if unknown := observe.CheckLabels(f); len(unknown) > 0 {
				t.Errorf("unbounded labels %v", unknown)
			}
			for _, name := range f.Names() {
				if strings.HasPrefix(name, "jfds_") {
					t.Errorf("Distribution family %s", name)
				}
			}
			for _, v := range f.LabelValues() {
				if strings.Contains(v, "/") || strings.Contains(v, "127.0.0.1") || strings.Contains(v, "fixture.bin") || v == "admin" {
					t.Errorf("path or fixture principal in label %q", v)
				}
			}
			wantFamilies := []string{
				// OBS-06
				"artifactweave_schedule_fires_total", "artifactweave_schedule_runs_total",
				"artifactweave_schedule_run_duration_seconds", "artifactweave_schedule_lag_seconds",
				"artifactweave_workers_executions_total", "artifactweave_workers_skipped_total",
				"artifactweave_workers_execution_duration_seconds", "artifactweave_workers_execution_queued_seconds",
				"artifactweave_workers_execution_cpu_seconds_total", "artifactweave_workers_execution_peak_heap_bytes",
				"artifactweave_workers_saved", "artifactweave_workers_before_action_duration_seconds",
				"jfwks_execution_count_count", "jfwks_execution_cpu_time_count", "jfwks_execution_time_count",
				"jfwks_execution_failure_count", "jfwks_execution_success_count", "jfwks_execution_processing_count",
				"jfwks_workers_count_total",
				// OBS-03
				"artifactweave_http_server_requests_total", "artifactweave_http_server_request_duration_seconds", "artifactweave_http_server_active_requests",
				"artifactweave_work_runs_total", "artifactweave_work_items", "artifactweave_work_oldest_pending_seconds",
				// OBS-05
				"artifactweave_upstream_requests_total", "artifactweave_upstream_request_duration_seconds", "artifactweave_upstream_active_requests",
				"artifactweave_remote_cache_reads_total", "artifactweave_remote_offline_transitions_total", "artifactweave_remote_offline",
				"artifactweave_blob_operations_total", "artifactweave_blob_operation_duration_seconds",
				"artifactweave_blob_bytes_read_bytes_total", "artifactweave_blob_bytes_written_bytes_total",
				// OBS-04
				"jfrt_stg_summary_checkpoint_binaries_total", "jfrt_stg_summary_checkpoint_binaries_size_bytes",
				"jfrt_stg_summary_checkpoint_time_total", "jfrt_stg_summary_files_total", "jfrt_stg_summary_folders_total", "jfrt_stg_summary_size_bytes",
				"jfrt_repo_by_type_total", "jfrt_stg_summary_repo_count_total", "jfrt_stg_summary_repo_files_total",
				"jfrt_stg_summary_repo_folders_total", "jfrt_stg_summary_repo_size_bytes", "jfrt_stg_summary_repo_max_files_total",
				"jfrt_stg_summary_repo_max_folders_total", "jfrt_stg_summary_repo_max_size_bytes",
				"artifactweave_storage_items", "artifactweave_storage_sample_age_seconds",
				"jfrt_db_connections_active_total", "jfrt_db_connections_idle_total", "jfrt_db_connections_max_active_total",
				"artifactweave_db_connections_wait_total", "artifactweave_db_connections_wait_duration_seconds_total",
				"artifactweave_gc_passes_total", "artifactweave_gc_pass_duration_seconds", "artifactweave_gc_blobs_deleted_total",
				"artifactweave_gc_bytes_freed_bytes_total", "artifactweave_gc_trash_purged_total", "artifactweave_gc_uploads_reaped_total",
				"app_disk_used_bytes", "app_disk_free_bytes", "artifactweave_runtime_heap_in_use_bytes",
				"artifactweave_runtime_heap_limit_bytes", "artifactweave_runtime_goroutines", "artifactweave_runtime_processors",
				"artifactweave_runtime_gc_pause_seconds_total", "artifactweave_process_start_time_seconds",
			}
			if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
				wantFamilies = append(wantFamilies, "artifactweave_process_cpu_seconds_total")
			}
			if runtime.GOOS == "linux" {
				wantFamilies = append(wantFamilies, "artifactweave_process_resident_memory_bytes", "artifactweave_process_open_fds")
			}
			for _, name := range wantFamilies {
				if !f.Has(name) {
					t.Errorf("missing family %s", name)
				}
			}
		})
	}
}

func TestUnitMetricsServicePrefixes(t *testing.T) {
	router := NewRouter(RouterConfig{}).(*chi.Mux)
	for route := range servedRoutes(t, router) {
		_, path, _ := strings.Cut(route, " ")
		prefix, _, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
		if prefix == "" || strings.HasPrefix(prefix, "{") {
			continue
		}
		if got := metricsService(httptest.NewRequest(http.MethodGet, "/"+prefix+"/example", nil)); got != prefix {
			t.Errorf("mounted %s classified as %s", prefix, got)
		}
	}
	if got := metricsService(httptest.NewRequest(http.MethodGet, "/unmounted/example", nil)); got != "other" {
		t.Fatal(got)
	}
}
