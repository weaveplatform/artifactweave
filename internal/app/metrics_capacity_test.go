package app

import (
	"context"
	"net/http"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	appsql "github.com/weaveplatform/artifactweave/internal/app/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/artifacts"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/gc"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/usage"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/blobtest"
	"github.com/weaveplatform/artifactweave/internal/platform/observe"
	"github.com/weaveplatform/artifactweave/internal/platform/observe/observetest"
	"github.com/weaveplatform/artifactweave/internal/platform/schedule"
)

func waitMetricsFixture(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.NewTimer(15 * time.Second)
	defer deadline.Stop()
	poll := time.NewTicker(10 * time.Millisecond)
	defer poll.Stop()
	for !condition() {
		select {
		case <-poll.C:
		case <-deadline.C:
			t.Fatal("metrics fixture did not reach the expected state")
		}
	}
}

func runMetricsGC(t *testing.T, h http.Handler) {
	t.Helper()
	rec := do(t, h, http.MethodPost, "/artifactory/api/system/storage/gc", basic("admin", "metrics-fixture-password"), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("manual garbage collection: %d %s", rec.Code, rec.Body)
	}
}

func readMetricsFixture(t *testing.T, h http.Handler) observetest.Families {
	t.Helper()
	rec := do(t, h, http.MethodGet, metricsPath, basic("admin", "metrics-fixture-password"), "")
	checkMetricsAnswer(t, rec, http.StatusOK)
	return observetest.Parse(t, rec.Body.String())
}

func readMetricsProvider(t *testing.T, telemetry *observe.Telemetry) observetest.Families {
	t.Helper()
	var out strings.Builder
	if err := telemetry.WriteText(t.Context(), &out, nil); err != nil {
		t.Fatal(err)
	}
	return observetest.Parse(t, out.String())
}

func checkMetricValue(t *testing.T, families observetest.Families, name string, labels map[string]string, want float64) {
	t.Helper()
	if got, ok := families.Value(name, labels); !ok || got != want {
		t.Errorf("%s %v: %v, present %t, want %v", name, labels, got, ok, want)
	}
}

func newMetricsProvider(t *testing.T) *observe.Telemetry {
	t.Helper()
	provider, err := observe.New(observe.Options{Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := provider.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return provider
}

func TestAccMetricsStorage(t *testing.T) {
	rt, h := testMetricsRouter(t, true, false)
	exerciseMetrics(t, rt, h)
	expected, err := usage.Summarize(t.Context(), rt.Store, rt.location)
	if err != nil || expected.BinariesCount < 1 || expected.ArtifactsCount < 1 {
		t.Fatalf("fixture storage: %+v, %v", expected, err)
	}
	waitMetricsFixture(t, func() bool {
		s, _, ok := rt.usageSampler.Latest()
		return ok && s.BinariesCount == expected.BinariesCount && s.ArtifactsCount == expected.ArtifactsCount
	})
	f := readMetricsFixture(t, h)
	for name, want := range map[string]int64{
		"jfrt_stg_summary_checkpoint_binaries_total":      expected.BinariesCount,
		"jfrt_stg_summary_checkpoint_binaries_size_bytes": expected.BinariesSize,
		"jfrt_stg_summary_files_total":                    expected.ArtifactsCount,
		"jfrt_stg_summary_folders_total":                  expected.ItemsCount - expected.ArtifactsCount,
		"jfrt_stg_summary_size_bytes":                     expected.ArtifactsSize,
		"artifactweave_storage_items":                     expected.ItemsCount,
	} {
		checkMetricValue(t, f, name, nil, float64(want))
	}
	const checkpoint = "jfrt_stg_summary_checkpoint_time_total"
	got, ok := f.Value(checkpoint, nil)
	if !ok || got <= 0 || got > float64(time.Now().UnixMilli()) || f.Type(checkpoint) != "gauge" {
		t.Errorf("storage checkpoint: %v, present %t, type %q", got, ok, f.Type(checkpoint))
	}
	if f.Has("jfrt_storage_current_total_size_bytes") {
		t.Error("unsupported JFrog storage-current-size family")
	}
}

func TestAccMetricsGarbageCollection(t *testing.T) {
	cfg := testConfig(t)
	cfg.Bootstrap.AdminPassword = "metrics-fixture-password"
	start := time.Now().UTC().Add(-time.Hour).Truncate(time.Minute)
	clock := &scheduleClock{now: start}
	rt := openScheduleInstance(t, cfg, clock).rt
	h := metricsRouter(rt)
	ref := schedule.Reference{Kind: gc.ScheduleKind, Key: "gcConfig"}
	if _, err := rt.scheduler.Configure(t.Context(), ref, "0 * * * * ?", "", true); err != nil {
		t.Fatal(err)
	}
	seed := func(content string) int64 {
		t.Helper()
		info := blobtest.Put(t.Context(), t, rt.Blobs, []byte(content))
		sum := info.Digests.SHA256
		row := blob.Blob{
			Checksums: kernel.Checksums{SHA256: sum}, Size: info.Size, Created: start.Add(-2 * cfg.Artifacts().GCGrace),
		}
		if _, err := rt.Store.Blobs().Ref(t.Context(), row, 1); err != nil {
			t.Fatal(err)
		}
		if _, err := rt.Store.Blobs().Unref(t.Context(), sum, 1); err != nil {
			t.Fatal(err)
		}
		return info.Size
	}
	const passes = "artifactweave_gc_passes_total"
	const duration = "artifactweave_gc_pass_duration_seconds"
	outcome := map[string]string{"outcome": "completed"}
	check := func(f observetest.Families, count, freed float64) {
		t.Helper()
		checkMetricValue(t, f, passes, outcome, count)
		checkMetricValue(t, f, duration+"_count", nil, count)
		if elapsed, ok := f.Value(duration+"_sum", nil); !ok || elapsed <= 0 {
			t.Errorf("measured pass time: %v, present %t", elapsed, ok)
		}
		checkMetricValue(t, f, "artifactweave_gc_blobs_deleted_total", nil, count)
		checkMetricValue(t, f, "artifactweave_gc_bytes_freed_bytes_total", nil, freed)
		for _, name := range []string{
			"jfrt_artifacts_gc_duration_seconds", "jfrt_artifacts_gc_binaries_total",
			"jfrt_artifacts_gc_size_cleaned_bytes", "jfrt_artifacts_gc_current_size_bytes",
		} {
			if f.Has(name) {
				t.Errorf("unsupported JFrog GC metric %s", name)
			}
		}
	}
	freed := seed("scheduled collection fixture")
	clock.Set(start.Add(time.Minute))
	waitMetricsFixture(t, func() bool {
		// The histogram is recorded just before the report quantities. Observe
		// the last recording in the hook before reading the complete result.
		return readMetricsProvider(t, rt.Telemetry).Has("artifactweave_gc_uploads_reaped_total")
	})
	check(readMetricsFixture(t, h), 1, float64(freed))
	freed += seed("manual collection fixture")
	runMetricsGC(t, h)
	check(readMetricsFixture(t, h), 2, float64(freed))
}

func TestUnitMetricsRuntime(t *testing.T) {
	telemetry := newMetricsProvider(t)
	started := time.Now().Add(-time.Second)
	registerRuntimeMetrics(telemetry.Meters().Meter(artifactMetricsScope), started)
	f := readMetricsProvider(t, telemetry)
	for _, name := range []string{
		"artifactweave_runtime_heap_in_use_bytes", "artifactweave_runtime_heap_limit_bytes",
		"artifactweave_runtime_goroutines", "artifactweave_runtime_processors",
	} {
		if value, ok := f.Value(name, nil); !ok || value <= 0 || f.Type(name) != "gauge" {
			t.Errorf("%s: %v, present %t, type %q", name, value, ok, f.Type(name))
		}
	}
	checkMetricValue(t, f, "artifactweave_runtime_processors", nil, float64(runtime.NumCPU()))
	checkMetricValue(t, f, "artifactweave_process_start_time_seconds", nil, float64(started.UnixNano())/float64(time.Second))
	if value, ok := f.Value("artifactweave_runtime_gc_pause_seconds_total", nil); !ok || value < 0 || f.Type("artifactweave_runtime_gc_pause_seconds_total") != "counter" {
		t.Errorf("GC pause time: %v, present %t, type %q", value, ok, f.Type("artifactweave_runtime_gc_pause_seconds_total"))
	}
	cpu := runtime.GOOS != "windows" // The hosted unit matrix is Linux, macOS and Windows.
	linux := runtime.GOOS == "linux"
	for _, row := range []struct {
		name string
		kind string
		want bool
	}{
		{"artifactweave_process_cpu_seconds_total", "counter", cpu},
		{"artifactweave_process_resident_memory_bytes", "gauge", linux},
		{"artifactweave_process_open_fds", "gauge", linux},
	} {
		if value, ok := f.Value(row.name, nil); f.Has(row.name) != row.want || row.want && (!ok || value <= 0 || f.Type(row.name) != row.kind) {
			t.Errorf("%s on %s: %v, present %t, want present %t with type %s", row.name, runtime.GOOS, value, ok, row.want, row.kind)
		}
	}
	if len(f.Labels()) != 0 {
		t.Errorf("process families contain labels: %v", f.Labels())
	}
}

func TestAccMetricsDisk(t *testing.T) {
	t.Run("data directory", func(t *testing.T) {
		rt, h := testMetricsRouter(t, true, false)
		disk := usage.Capacity{Root: filepath.Dir(rt.location.Root)}
		total, usedBefore, err := disk.Measure(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		f := readMetricsFixture(t, h)
		_, usedAfter, err := disk.Measure(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		used, usedOK := f.Value("app_disk_used_bytes", nil)
		free, freeOK := f.Value("app_disk_free_bytes", nil)
		if !usedOK || !freeOK || used <= 0 || free <= 0 || used+free != float64(total) {
			t.Fatalf("disk used %v (%t), free %v (%t), size %d", used, usedOK, free, freeOK, total)
		}
		if usedBefore == usedAfter && used != float64(usedBefore) {
			t.Errorf("disk used %v, want %v; free %v, want %v", used, usedBefore, free, total-usedBefore)
		}
	})
	t.Run("unmeasurable data directory", func(t *testing.T) {
		provider := newMetricsProvider(t)
		st := inmem.New()
		module, err := artifacts.New(artifacts.Deps{
			Meters: provider.Meters(), Store: st, UsageSampler: usage.NewSampler(st, usage.Location{}, nil),
			DataDir: filepath.Join(t.TempDir(), "missing"),
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(module.Close)
		f := readMetricsProvider(t, provider)
		if f.Has("app_disk_used_bytes") || f.Has("app_disk_free_bytes") {
			t.Fatalf("unknown disk capacity yielded a family: %v", f.Names())
		}
	})
}

func TestUnitJFrogFamiliesAreListed(t *testing.T) {
	t.Run("OBS-04", assertStorageFamiliesAreListed)
}

func assertStorageFamiliesAreListed(t *testing.T) {
	t.Helper()
	provider := newMetricsProvider(t)
	stored, err := openStore(t.Context(), testConfig(t), appsql.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := stored.Close(); err != nil {
			t.Error(err)
		}
	})
	registerDatabaseMetrics(provider.Meters().Meter(artifactMetricsScope), stored.DB())
	st := inmem.New()
	sampler := usage.NewSampler(st, usage.Location{}, nil)
	module, err := artifacts.New(artifacts.Deps{Meters: provider.Meters(), Store: st, UsageSampler: sampler, DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(module.Close)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		sampler.Run(ctx, time.Hour)
	}()
	defer func() {
		cancel()
		<-done
	}()
	waitMetricsFixture(t, func() bool {
		_, _, ok := sampler.Latest()
		return ok
	})
	f := readMetricsProvider(t, provider)
	if !f.Has("app_disk_used_bytes") || !f.Has("jfrt_stg_summary_checkpoint_binaries_total") {
		t.Fatalf("guard fixture exposed no storage/disk families: %v", f.Names())
	}
	assertJFrogFamiliesAreListed(t, f, "OBS-04")
}
