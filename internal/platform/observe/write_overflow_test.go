package observe

import (
	"errors"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/instrumentation"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

type testLabelNames []string

func (names testLabelNames) Labels() []string { return names }

func TestUnitWriteTextSDKOverflow(t *testing.T) {
	overflow := attribute.NewSet(attribute.Bool("otel.metric.overflow", true))
	ordinary := attribute.NewSet(attribute.String("kind", "true"))

	for _, row := range []struct {
		name     string
		attrs    attribute.Set
		ordinary string
	}{
		{"labelled", ordinary, `sdk_jobs{kind="true"} 1`},
		{"unlabelled", attribute.NewSet(), "sdk_jobs 1"},
	} {
		for _, order := range []string{"ordinary first", "overflow first"} {
			t.Run(row.name+"/"+order, func(t *testing.T) {
				points := []metricdata.DataPoint[int64]{
					{Attributes: row.attrs, Value: 1},
					{Attributes: overflow, Value: 2},
				}
				if order == "overflow first" {
					points[0], points[1] = points[1], points[0]
				}
				m := metricdata.Metrics{
					Name: "sdk_jobs", Description: "Jobs",
					Data: metricdata.Sum[int64]{IsMonotonic: true, DataPoints: points},
				}
				want := "# HELP sdk_jobs Jobs\n# TYPE sdk_jobs counter\n" + row.ordinary + "\n" + `sdk_jobs{otel_metric_overflow="true"} 2` + "\n"
				requireOverflowText(t, m, want)
			})
		}
	}

	t.Run("histogram", func(t *testing.T) {
		m := metricdata.Metrics{
			Name: "sdk_duration", Description: "Job duration",
			Data: metricdata.Histogram[float64]{DataPoints: []metricdata.HistogramDataPoint[float64]{
				{Attributes: overflow, Bounds: []float64{1, 5}, BucketCounts: []uint64{2, 3, 1}, Count: 6, Sum: 14},
				{Attributes: ordinary, Bounds: []float64{1, 5}, BucketCounts: []uint64{1, 1, 0}, Count: 2, Sum: 3},
			}},
		}
		requireOverflowText(t, m, `# HELP sdk_duration Job duration
# TYPE sdk_duration histogram
sdk_duration_bucket{kind="true",le="1"} 1
sdk_duration_bucket{kind="true",le="5"} 2
sdk_duration_bucket{kind="true",le="+Inf"} 2
sdk_duration_sum{kind="true"} 3
sdk_duration_count{kind="true"} 2
sdk_duration_bucket{otel_metric_overflow="true",le="1"} 2
sdk_duration_bucket{otel_metric_overflow="true",le="5"} 5
sdk_duration_bucket{otel_metric_overflow="true",le="+Inf"} 6
sdk_duration_sum{otel_metric_overflow="true"} 14
sdk_duration_count{otel_metric_overflow="true"} 6
`)
	})

	t.Run("allow-listed labels", func(t *testing.T) {
		labels := testLabelNames{"kind", "le", "otel_metric_overflow"}
		if unknown := CheckLabels(labels); len(unknown) != 0 {
			t.Fatalf("unknown labels %v", unknown)
		}
	})
}

func requireOverflowText(t *testing.T, m metricdata.Metrics, want string) {
	t.Helper()
	rm := metricdata.ResourceMetrics{ScopeMetrics: []metricdata.ScopeMetrics{
		{Scope: instrumentation.Scope{Name: "sdk"}, Metrics: []metricdata.Metrics{m}},
	}}
	var out strings.Builder
	if err := writeFamilies(&out, rm, nil); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != want {
		t.Fatalf("scrape:\n%s\nwant:\n%s", got, want)
	}
}

func TestUnitWriteTextRefusesInvalidOverflowLabels(t *testing.T) {
	for _, row := range []struct {
		name  string
		attrs []attribute.KeyValue
		label string
	}{
		{"false marker", []attribute.KeyValue{attribute.Bool("otel.metric.overflow", false)}, "otel.metric.overflow"},
		{"string marker", []attribute.KeyValue{attribute.String("otel.metric.overflow", "true")}, "otel.metric.overflow"},
		{"mixed marker", []attribute.KeyValue{attribute.Bool("otel.metric.overflow", true), attribute.String("kind", "true")}, "otel.metric.overflow"},
		{"reserved output label", []attribute.KeyValue{attribute.Bool("otel_metric_overflow", true)}, "otel_metric_overflow"},
		{"unrelated dotted label", []attribute.KeyValue{attribute.String("some.label", "true")}, "some.label"},
	} {
		t.Run(row.name, func(t *testing.T) {
			m := metricdata.Metrics{Name: "sdk_jobs", Data: metricdata.Gauge[int64]{
				DataPoints: []metricdata.DataPoint[int64]{{Attributes: attribute.NewSet(row.attrs...), Value: 1}},
			}}
			requireInvalidOverflowFamily(t, []metricdata.ScopeMetrics{
				{Scope: instrumentation.Scope{Name: "sdk"}, Metrics: []metricdata.Metrics{m}},
			}, row.label, "sdk")
		})
	}
}

func TestUnitWriteTextRefusesOverflowFamilyConflicts(t *testing.T) {
	overflowPoint := metricdata.DataPoint[int64]{Attributes: attribute.NewSet(attribute.Bool("otel.metric.overflow", true)), Value: 2}
	overflow := metricdata.Metrics{Name: "sdk_jobs", Data: metricdata.Gauge[int64]{DataPoints: []metricdata.DataPoint[int64]{overflowPoint}}}
	ordinaryPoint := metricdata.DataPoint[int64]{Attributes: attribute.NewSet(attribute.String("kind", "true")), Value: 1}
	otherLabel := metricdata.DataPoint[int64]{Attributes: attribute.NewSet(attribute.String("outcome", "true")), Value: 3}
	counter := metricdata.Metrics{Name: "sdk_jobs", Data: metricdata.Sum[int64]{
		IsMonotonic: true, DataPoints: []metricdata.DataPoint[int64]{ordinaryPoint},
	}}
	for _, row := range []struct {
		name          string
		first, second metricdata.Metrics
		message       string
	}{
		{"duplicate overflow points", overflow, overflow, "emit the same series"},
		{"conflicting metric types with overflow first", overflow, counter, "conflicting types"},
		{"conflicting metric types with overflow second", counter, overflow, "conflicting types"},
	} {
		t.Run(row.name, func(t *testing.T) {
			requireInvalidOverflowFamily(t, []metricdata.ScopeMetrics{
				{Scope: instrumentation.Scope{Name: "first"}, Metrics: []metricdata.Metrics{row.first}},
				{Scope: instrumentation.Scope{Name: "second"}, Metrics: []metricdata.Metrics{row.second}},
			}, row.message, "first", "second")
		})
	}
	t.Run("conflicting ordinary labels", func(t *testing.T) {
		ordinary := metricdata.Metrics{Name: "sdk_jobs", Data: metricdata.Gauge[int64]{DataPoints: []metricdata.DataPoint[int64]{ordinaryPoint}}}
		other := metricdata.Metrics{Name: "sdk_jobs", Data: metricdata.Gauge[int64]{DataPoints: []metricdata.DataPoint[int64]{otherLabel}}}
		requireInvalidOverflowFamily(t, []metricdata.ScopeMetrics{
			{Scope: instrumentation.Scope{Name: "overflow"}, Metrics: []metricdata.Metrics{overflow}},
			{Scope: instrumentation.Scope{Name: "first"}, Metrics: []metricdata.Metrics{ordinary}},
			{Scope: instrumentation.Scope{Name: "second"}, Metrics: []metricdata.Metrics{other}},
		}, "conflicting labels", "first", "second")
	})
}

func requireInvalidOverflowFamily(t *testing.T, scopes []metricdata.ScopeMetrics, want ...string) {
	t.Helper()
	valid := metricdata.ScopeMetrics{Scope: instrumentation.Scope{Name: "valid"}, Metrics: []metricdata.Metrics{
		{Name: "aaa_valid", Data: metricdata.Gauge[int64]{DataPoints: []metricdata.DataPoint[int64]{{Value: 1}}}},
	}}
	rm := metricdata.ResourceMetrics{ScopeMetrics: append([]metricdata.ScopeMetrics{valid}, scopes...)}
	var out strings.Builder
	err := writeFamilies(&out, rm, nil)
	if !errors.Is(err, errFamily) || out.Len() != 0 {
		t.Fatalf("text %q, error %v", out.String(), err)
	}
	for _, fragment := range append([]string{"sdk_jobs"}, want...) {
		if !strings.Contains(err.Error(), fragment) {
			t.Errorf("error %q does not contain %q", err, fragment)
		}
	}
}
