package observetest

import (
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/platform/observe"
)

// New returns an enabled, isolated telemetry provider scoped to tb.
func New(tb testing.TB) *observe.Telemetry {
	tb.Helper()
	tel, err := observe.New(observe.Options{Enabled: true})
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() {
		if err := tel.Shutdown(tb.Context()); err != nil {
			tb.Error(err)
		}
	})
	return tel
}

// Collect checks the exported text as well as the recorded measurements.
func Collect(tb testing.TB, tel *observe.Telemetry) Families {
	tb.Helper()
	var b strings.Builder
	if err := tel.WriteText(tb.Context(), &b, nil); err != nil {
		tb.Fatal(err)
	}
	return Parse(tb, b.String())
}

// CheckValue requires a sample with exactly these labels, including when want is zero.
func (f Families) CheckValue(tb testing.TB, name string, labels map[string]string, want float64) {
	tb.Helper()
	if got, ok := f.Value(name, labels); !ok || got != want {
		tb.Errorf("%s%v = %g (present=%t), want %g", name, labels, got, ok, want)
	}
}
