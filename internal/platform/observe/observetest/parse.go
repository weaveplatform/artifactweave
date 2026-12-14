package observetest

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
)

type point struct {
	labels map[string]string
	value  float64
}

// Families indexes the parsed family headers and samples of one scrape.
type Families struct {
	types  map[string]string
	points map[string][]point
	labels map[string]bool
}

// Parse fails the calling test if text is not Prometheus 0.0.4 exposition.
func Parse(tb testing.TB, text string) Families {
	tb.Helper()
	parser := expfmt.NewTextParser(model.LegacyValidation)
	parsed, err := parser.TextToMetricFamilies(strings.NewReader(text))
	if err != nil {
		tb.Fatalf("parse telemetry scrape: %v", err)
	}
	f := Families{types: map[string]string{}, points: map[string][]point{}, labels: map[string]bool{}}
	for name, family := range parsed {
		kind := strings.ToLower(family.GetType().String())
		f.types[name] = kind
		for _, m := range family.GetMetric() {
			labels := map[string]string{}
			for _, pair := range m.GetLabel() {
				labels[pair.GetName()] = pair.GetValue()
				f.labels[pair.GetName()] = true
			}
			switch kind {
			case "counter":
				f.points[name] = append(f.points[name], point{labels, m.GetCounter().GetValue()})
			case "gauge":
				f.points[name] = append(f.points[name], point{labels, m.GetGauge().GetValue()})
			case "histogram":
				h := m.GetHistogram()
				f.points[name+"_sum"] = append(f.points[name+"_sum"], point{labels, h.GetSampleSum()})
				f.points[name+"_count"] = append(f.points[name+"_count"], point{labels, float64(h.GetSampleCount())})
				for _, b := range h.GetBucket() {
					bucket := maps.Clone(labels)
					bucket["le"] = strconv.FormatFloat(b.GetUpperBound(), 'g', -1, 64)
					f.labels["le"] = true
					f.points[name+"_bucket"] = append(f.points[name+"_bucket"], point{bucket, float64(b.GetCumulativeCount())})
				}
			}
		}
	}
	return f
}

// Names returns all family names in the scrape.
func (f Families) Names() []string { return slices.Sorted(maps.Keys(f.types)) }

// LabelValues returns every distinct sample label value, including histogram boundaries.
func (f Families) LabelValues() []string {
	values := map[string]bool{}
	for _, samples := range f.points {
		for _, sample := range samples {
			for _, value := range sample.labels {
				values[value] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(values))
}

// Has reports whether the scrape contains the named family.
func (f Families) Has(name string) bool { _, ok := f.types[name]; return ok }

// Type returns the Prometheus type in lowercase, or an empty string if absent.
func (f Families) Type(name string) string { return f.types[name] }

// Value looks up a sample by its name and complete label set.
func (f Families) Value(name string, labels map[string]string) (float64, bool) {
	for _, p := range f.points[name] {
		if maps.Equal(p.labels, labels) {
			return p.value, true
		}
	}
	return 0, false
}

// Labels returns the distinct label names used in samples, including histogram boundaries.
func (f Families) Labels() []string { return slices.Sorted(maps.Keys(f.labels)) }
