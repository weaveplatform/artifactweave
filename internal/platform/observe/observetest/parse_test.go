package observetest_test

import (
	"strings"
	"testing"

	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
)

func TestUnitParserReservesHistogramSampleNames(t *testing.T) {
	const histogram = "# HELP latency Duration\n# TYPE latency histogram\n" +
		"latency_bucket{le=\"+Inf\"} 1\nlatency_sum 2\nlatency_count 1\n"
	for _, suffix := range []string{"_bucket", "_sum", "_count"} {
		t.Run(suffix, func(t *testing.T) {
			name := "latency" + suffix
			// Even with disjoint sample labels, the scalar header resolves to the histogram.
			scalar := "# HELP " + name + " Other\n# TYPE " + name + " gauge\n" + name + "{kind=\"other\"} 3\n"
			parser := expfmt.NewTextParser(model.LegacyValidation)
			if _, err := parser.TextToMetricFamilies(strings.NewReader(histogram + scalar)); err == nil {
				t.Fatalf("parser accepted a histogram and a separate %q family", name)
			}
		})
	}
}
