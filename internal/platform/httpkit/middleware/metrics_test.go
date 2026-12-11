package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/platform/observe"
	"github.com/weaveplatform/artifactweave/internal/platform/observe/observetest"
)

func requestMeter(t *testing.T) (func(http.Handler) http.Handler, func() observetest.Families) {
	t.Helper()
	tel, err := observe.New(observe.Options{Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := tel.Shutdown(t.Context()); err != nil {
			t.Error(err)
		}
	})
	return Metrics(tel.Meters(), func(r *http.Request) string {
			if strings.HasPrefix(r.URL.Path, "/artifactory/") {
				return "artifactory"
			}
			return "other"
		}), func() observetest.Families {
			t.Helper()
			var text strings.Builder
			if err := tel.WriteText(t.Context(), &text, nil); err != nil {
				t.Fatal(err)
			}
			return observetest.Parse(t, text.String())
		}
}

func TestUnitMetricsCountsRequests(t *testing.T) {
	wrap, scrape := requestMeter(t)
	service := map[string]string{"service": "artifactory"}
	assertSample := func(f observetest.Families, name string, labels map[string]string, want float64) {
		t.Helper()
		if got, ok := f.Value(name, labels); !ok || got != want {
			t.Errorf("%s %v = %g, %v; want %g", name, labels, got, ok, want)
		}
	}
	for _, row := range []struct {
		code  int
		abort bool
	}{{0, false}, {200, false}, {401, false}, {429, false}, {503, false}, {206, true}, {0, true}} {
		h := wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			assertSample(scrape(), "artifactweave_http_server_active_requests", service, 1)
			if row.code != 0 {
				w.WriteHeader(row.code)
			}
			if row.abort {
				panic(http.ErrAbortHandler)
			}
		}))
		func() {
			defer func() {
				if got := recover(); (row.abort && got != http.ErrAbortHandler) || (!row.abort && got != nil) {
					t.Fatalf("panic: %v", got)
				}
			}()
			h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/artifactory/api/example", nil))
		}()
	}
	f := scrape()
	assertSample(f, "artifactweave_http_server_active_requests", service, 0)
	for status, want := range map[string]float64{"200": 2, "401": 1, "429": 1, "503": 1, "206": 1, "aborted": 1} {
		assertSample(f, "artifactweave_http_server_requests_total", map[string]string{"method": "GET", "service": "artifactory", "status": status}, want)
	}
	for class, want := range map[string]float64{"2xx": 3, "4xx": 2, "5xx": 1, "aborted": 1} {
		labels := map[string]string{"method": "GET", "service": "artifactory", "status_class": class}
		assertSample(f, "artifactweave_http_server_request_duration_seconds_count", labels, want)
		for _, le := range []string{"0.005", "0.025", "0.1", "0.25", "0.5", "1", "2.5", "5", "10", "30", "60", "300"} {
			labels["le"] = le
			if _, ok := f.Value("artifactweave_http_server_request_duration_seconds_bucket", labels); !ok {
				t.Errorf("missing bucket %v", labels)
			}
		}
	}
}

func TestUnitMetricsBoundsLabels(t *testing.T) {
	wrap, scrape := requestMeter(t)
	h := wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) }))
	for _, method := range []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "CONNECT", "OPTIONS", "TRACE", "CUSTOM", "CUSTOM2"} {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(method, "/unmounted/fixture", nil))
	}
	f := scrape()
	for _, method := range []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "CONNECT", "OPTIONS", "TRACE", "OTHER"} {
		got, ok := f.Value("artifactweave_http_server_requests_total", map[string]string{"service": "other", "method": method, "status": "404"})
		want := 1.0
		if method == "OTHER" {
			want = 2
		}
		if !ok || got != want {
			t.Errorf("%s: %g, %v", method, got, ok)
		}
	}
}
