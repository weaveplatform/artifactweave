package observe_test

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"

	"github.com/weaveplatform/artifactweave/internal/platform/observe"
	"github.com/weaveplatform/artifactweave/internal/platform/observe/observetest"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
)

func enabled(t *testing.T) *observe.Telemetry {
	t.Helper()
	tel, err := observe.New(observe.Options{Enabled: true, CollectInterval: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := tel.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	if !tel.Enabled() || tel.CollectInterval() != time.Minute {
		t.Fatalf("enabled %v, interval %s", tel.Enabled(), tel.CollectInterval())
	}
	return tel
}

func scrape(t *testing.T, tel *observe.Telemetry, keep func(string) bool) string {
	t.Helper()
	var b strings.Builder
	if err := tel.WriteText(t.Context(), &b, keep); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestUnitWriteTextParses(t *testing.T) {
	tel := enabled(t)
	c, err := tel.Meters().Meter("work").Int64Counter("artifactweave.work.runs", metric.WithDescription("Work runs"))
	if err != nil {
		t.Fatal(err)
	}
	c.Add(t.Context(), 3, metric.WithAttributes(attribute.String("kind", "reindex")))
	f := observetest.Parse(t, scrape(t, tel, nil))
	if v, ok := f.Value("artifactweave_work_runs_total", map[string]string{"kind": "reindex"}); !ok || v != 3 ||
		f.Type("artifactweave_work_runs_total") != "counter" || !f.Has("artifactweave_work_runs_total") ||
		len(observe.CheckLabels(f)) != 0 || observe.ContentType != "text/plain; version=0.0.4; charset=utf-8" {
		t.Fatal("queue counter", v, ok, f)
	}
}

func TestUnitWriteTextForms(t *testing.T) {
	tel := enabled(t)
	m := tel.Meters().Meter("forms")
	for _, test := range []struct {
		name   string
		record func() error
	}{
		{"counter", func() error {
			c, err := m.Float64Counter("work.runs", metric.WithDescription("Work runs"))
			if err == nil {
				c.Add(t.Context(), 1.5)
			}
			return err
		}},
		{"gauge", func() error {
			g, err := m.Int64Gauge("jfrt_gauge_total", metric.WithDescription("Current jobs"))
			if err == nil {
				for _, k := range []string{"z", "a"} {
					g.Record(t.Context(), 2, metric.WithAttributes(attribute.String("kind", k)))
				}
			}
			return err
		}},
		{"observable gauge", func() error {
			_, err := m.Float64ObservableGauge("work.age", metric.WithUnit("s"), metric.WithDescription("Age"), metric.WithFloat64Callback(func(_ context.Context, o metric.Float64Observer) error { o.Observe(2.5); return nil }))
			return err
		}},
		{"histogram", func() error {
			h, err := m.Int64Histogram("work.size", metric.WithUnit("By"), metric.WithDescription("Payload sizes"), metric.WithExplicitBucketBoundaries(2, 4))
			if err == nil {
				for _, n := range []int64{1, 3, 8} {
					h.Record(t.Context(), n, metric.WithAttributes(attribute.String("kind", "job")))
				}
			}
			return err
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := test.record(); err != nil {
				t.Fatal(err)
			}
		})
	}
	want := string(repopath.Read(t, "internal/platform/observe/testdata/forms.prom"))
	for range 2 {
		got := scrape(t, tel, nil)
		if got != want {
			t.Fatalf("scrape:\n%s\nwant:\n%s", got, want)
		}
		f := observetest.Parse(t, got)
		if v, ok := f.Value("work_size_bytes_bucket", map[string]string{"kind": "job", "le": "4"}); !ok || v != 2 || !slices.Equal(f.Labels(), []string{"kind", "le"}) {
			t.Fatalf("histogram %v, %v; labels %v", v, ok, f.Labels())
		}
	}
}

func TestUnitFamilyNames(t *testing.T) {
	for _, row := range []struct{ name, unit, kind, want string }{
		{"artifactweave.work.runs", "", "counter", "artifactweave_work_runs_total"},
		{"artifactweave.work.items", "", "gauge", "artifactweave_work_items"},
		{"artifactweave.work.oldest_pending", "s", "gauge", "artifactweave_work_oldest_pending_seconds"},
		{"net.traffic_total", "By", "counter", "net_traffic_bytes_total"},
		{"net.traffic_bytes_total", "By", "counter", "net_traffic_bytes_total"},
		{"work.age_seconds", "s", "gauge", "work_age_seconds"},
		{"jfds_jobs_total", "s", "gauge", "jfds_jobs_total"},
	} {
		t.Run(row.name, func(t *testing.T) {
			tel := enabled(t)
			m := tel.Meters().Meter("names")
			if row.kind == "counter" {
				c, err := m.Int64Counter(row.name, metric.WithUnit(row.unit))
				if err != nil {
					t.Fatal(err)
				}
				c.Add(t.Context(), 1)
			} else {
				g, err := m.Float64UpDownCounter(row.name, metric.WithUnit(row.unit))
				if err != nil {
					t.Fatal(err)
				}
				g.Add(t.Context(), -2)
			}
			f := observetest.Parse(t, scrape(t, tel, nil))
			if f.Type(row.want) != row.kind {
				t.Fatalf("type(%q) = %q", row.want, f.Type(row.want))
			}
		})
	}
}

func TestUnitWriteTextEscapes(t *testing.T) {
	tel := enabled(t)
	const value = "a\\b\"c\nd"
	g, err := tel.Meters().Meter("escape").Float64Gauge("hello", metric.WithDescription("a\\b\nc"))
	if err != nil {
		t.Fatal(err)
	}
	g.Record(t.Context(), 42, metric.WithAttributes(attribute.String("arbitrary", value)))
	got := scrape(t, tel, nil)
	if !strings.HasPrefix(got, "# HELP hello a\\\\b\\nc\n") {
		t.Fatal(got)
	}
	f := observetest.Parse(t, got)
	if v, ok := f.Value("hello", map[string]string{"arbitrary": value}); !ok || v != 42 || !slices.Equal(observe.CheckLabels(f), []string{"arbitrary"}) {
		t.Fatal(got)
	}
}

func recordGauge(t *testing.T, tel *observe.Telemetry, scope, name string, value int64, attrs ...attribute.KeyValue) {
	t.Helper()
	g, err := tel.Meters().Meter(scope).Int64Gauge(name, metric.WithDescription("Current jobs"))
	if err != nil {
		t.Fatal(err)
	}
	g.Record(t.Context(), value, metric.WithAttributes(attrs...))
}

func requireConflict(t *testing.T, tel *observe.Telemetry, name, first, second string) {
	t.Helper()
	var out strings.Builder
	err := tel.WriteText(t.Context(), &out, nil)
	if err == nil || out.Len() != 0 {
		t.Fatalf("text %q, error %v", out.String(), err)
	}
	for _, want := range []string{name, first, second} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}
}

func TestUnitWriteTextRefusesConflictingFamily(t *testing.T) {
	for _, conflict := range []string{"type", "labels"} {
		t.Run(conflict, func(t *testing.T) {
			tel := enabled(t)
			recordGauge(t, tel, "first", "shared.name", 1, attribute.String("kind", "a"))
			if conflict == "type" {
				c, err := tel.Meters().Meter("second").Int64Counter("shared_name")
				if err != nil {
					t.Fatal(err)
				}
				c.Add(t.Context(), 2, metric.WithAttributes(attribute.String("kind", "b")))
			} else {
				recordGauge(t, tel, "second", "shared_name", 2, attribute.String("outcome", "b"))
			}
			requireConflict(t, tel, "shared_name", "first", "second")
		})
	}
}

func TestUnitWriteTextRefusesDuplicateSeries(t *testing.T) {
	for _, test := range []struct {
		name          string
		first, second []attribute.KeyValue
	}{
		{"no labels", nil, nil},
		{"same values in different order", []attribute.KeyValue{attribute.String("state", "waiting"), attribute.String("kind", "job")}, []attribute.KeyValue{attribute.String("kind", "job"), attribute.String("state", "waiting")}},
		{"same text from different attribute types", []attribute.KeyValue{attribute.Int("kind", 1)}, []attribute.KeyValue{attribute.String("kind", "1")}},
	} {
		t.Run(test.name, func(t *testing.T) {
			tel := enabled(t)
			recordGauge(t, tel, "other", "aaa_valid", 3)
			recordGauge(t, tel, "scope-one", "shared.name", 1, test.first...)
			recordGauge(t, tel, "scope-two", "shared_name", 2, test.second...)
			requireConflict(t, tel, "shared_name", "scope-one", "scope-two")
		})
	}
}

func TestUnitWriteTextMergesDistinctSeries(t *testing.T) {
	tel := enabled(t)
	recordGauge(t, tel, "first", "shared.name", 1, attribute.String("kind", "a"))
	recordGauge(t, tel, "second", "shared_name", 2, attribute.String("kind", "b"))
	text := scrape(t, tel, nil)
	if strings.Count(text, "# TYPE shared_name ") != 1 || !strings.Contains(text, "shared_name{kind=\"a\"} 1\nshared_name{kind=\"b\"} 2\n") {
		t.Fatal(text)
	}
	f := observetest.Parse(t, text)
	if f.Type("shared_name") != "gauge" {
		t.Fatal("shared_name type", f.Type("shared_name"))
	}
	for kind, want := range map[string]float64{"a": 1, "b": 2} {
		if v, ok := f.Value("shared_name", map[string]string{"kind": kind}); !ok || v != want {
			t.Fatalf("kind %q = %v, %v; want %v", kind, v, ok, want)
		}
	}
}

func TestUnitWriteTextRefusesHistogramNameConflicts(t *testing.T) {
	for _, suffix := range []string{"_bucket", "_sum", "_count"} {
		t.Run(suffix, func(t *testing.T) {
			tel := enabled(t)
			h, err := tel.Meters().Meter("durations").Float64Histogram("job.duration", metric.WithUnit("s"))
			if err != nil {
				t.Fatal(err)
			}
			h.Record(t.Context(), 2)
			name := "job_duration_seconds" + suffix
			recordGauge(t, tel, "scalar", name, 1, attribute.String("kind", "other"))
			requireConflict(t, tel, name, "durations", "scalar")
			f := observetest.Parse(t, scrape(t, tel, func(family string) bool { return family == name }))
			if !f.Has(name) {
				t.Fatal("selected scalar missing", name)
			}
		})
	}
}

func TestUnitWriteTextKeeps(t *testing.T) {
	tel := enabled(t)
	for _, name := range []string{"jfds_jobs", "artifactweave.work.items"} {
		g, err := tel.Meters().Meter("filter").Int64Gauge(name)
		if err != nil {
			t.Fatal(err)
		}
		g.Record(t.Context(), 1)
	}
	f := observetest.Parse(t, scrape(t, tel, func(name string) bool { return strings.HasPrefix(name, "jfds_") }))
	if !f.Has("jfds_jobs") || f.Has("artifactweave_work_items") {
		t.Fatal(f)
	}
}

func TestUnitDisabledTelemetryIsInert(t *testing.T) {
	tel, err := observe.New(observe.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := tel.Meters().(noop.MeterProvider); !ok || tel.Enabled() {
		t.Fatal("expected disabled no-op provider")
	}
	_, err = tel.Meters().
		Meter("off").
		Int64ObservableGauge("none", metric.WithInt64Callback(func(context.Context, metric.Int64Observer) error { t.Fatal("disabled callback ran"); return nil }))
	if err != nil || scrape(t, tel, nil) != "" {
		t.Fatal("disabled scrape", err)
	}
	if err := tel.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := tel.WriteText(t.Context(), io.Discard, nil); !errors.Is(err, sdkmetric.ErrReaderShutdown) {
		t.Fatal("post-shutdown scrape", err)
	}
}

func TestUnitShutdownDrainsAdmittedCallbacks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tel, err := observe.New(observe.Options{Enabled: true})
		if err != nil {
			t.Fatal(err)
		}
		entered, release := make(chan struct{}), make(chan struct{})
		defer func() {
			select {
			case <-release:
			default:
				close(release)
			}
		}()
		_, err = tel.Meters().Meter("store").Int64ObservableGauge("rows", metric.WithInt64Callback(func(_ context.Context, o metric.Int64Observer) error {
			close(entered)
			<-release
			o.Observe(1)
			return nil
		}))
		if err != nil {
			t.Fatal(err)
		}
		scraped := make(chan error, 1)
		go func() { scraped <- tel.WriteText(t.Context(), io.Discard, nil) }()
		<-entered
		stopped := make(chan error, 1)
		go func() { stopped <- tel.Shutdown(t.Context()) }()
		synctest.Wait()
		select {
		case err := <-stopped:
			t.Fatalf("shutdown returned during a callback: %v", err)
		default:
		}
		if err := tel.WriteText(t.Context(), io.Discard, nil); !errors.Is(err, sdkmetric.ErrReaderShutdown) {
			t.Fatalf("new collection during shutdown: %v", err)
		}
		close(release)
		if err := <-scraped; err != nil {
			t.Fatal(err)
		}
		if err := <-stopped; err != nil {
			t.Fatal(err)
		}
	})
}

func TestUnitWriteTextPropagatesCallbackError(t *testing.T) {
	tel := enabled(t)
	want := errors.New("read stats")
	_, err := tel.Meters().Meter("work").Int64ObservableGauge("rows", metric.WithInt64Callback(func(context.Context, metric.Int64Observer) error { return want }))
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := tel.WriteText(t.Context(), &out, nil); !errors.Is(err, want) || out.Len() != 0 {
		t.Fatalf("text %q, error %v", out.String(), err)
	}
}
