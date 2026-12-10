package middleware

import (
	"errors"
	"net/http"
	"strconv"
	"sync"
	"time"

	chimiddleware "github.com/go-chi/chi/v5/middleware"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

type responseSeries struct {
	service, method string
	code            int
}

type responseAttrs struct {
	requests, duration metric.MeasurementOption
}

// Metrics observes the original method and every response, including middleware refusals.
// service must classify requests into a fixed set of mounted service names.
func Metrics(meters metric.MeterProvider, service func(*http.Request) string) func(http.Handler) http.Handler {
	if meters == nil {
		return func(next http.Handler) http.Handler { return next }
	}
	m := meters.Meter("artifactweave.http")
	requests, err := m.Int64Counter("artifactweave.http.server.requests", metric.WithDescription("Completed HTTP requests"))
	if err != nil {
		panic(err)
	}
	duration, err := m.Float64Histogram("artifactweave.http.server.request.duration",
		metric.WithDescription("HTTP request duration"), metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(0.005, 0.025, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 300))
	if err != nil {
		panic(err)
	}
	active, err := m.Int64UpDownCounter("artifactweave.http.server.active_requests", metric.WithDescription("HTTP requests in flight"))
	if err != nil {
		panic(err)
	}

	var labels requestLabelCache
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			name, method := service(r), boundedMethod(r.Method)
			attrs := labels.service(name)
			ctx := r.Context()
			active.Add(ctx, 1, attrs)
			ww := chimiddleware.NewWrapResponseWriter(w, r.ProtoMajor)
			defer func() {
				rec := recover()
				active.Add(ctx, -1, attrs)
				result := labels.response(responseSeries{name, method, responseCode(ww.Status(), rec)})
				requests.Add(ctx, 1, result.requests)
				duration.Record(ctx, time.Since(start).Seconds(), result.duration)
				if rec != nil {
					panic(rec)
				}
			}()
			next.ServeHTTP(ww, r)
		})
	}
}

// A normal empty response commits 200. RecoverPanic answers an unexpected panic
// with 500, while net/http closes an aborted stream without committing a status.
func responseCode(written int, recovered any) int {
	if written != 0 {
		return written
	}
	if recovered == nil {
		return http.StatusOK
	}
	if err, ok := recovered.(error); ok && errors.Is(err, http.ErrAbortHandler) {
		return 0
	}
	return http.StatusInternalServerError
}

type requestLabelCache struct{ services, responses sync.Map }

func (c *requestLabelCache) service(name string) metric.MeasurementOption {
	v, ok := c.services.Load(name)
	if !ok {
		v, _ = c.services.LoadOrStore(name, metric.WithAttributeSet(attribute.NewSet(attribute.String("service", name))))
	}
	return v.(metric.MeasurementOption)
}

func (c *requestLabelCache) response(key responseSeries) responseAttrs {
	if v, ok := c.responses.Load(key); ok {
		return v.(responseAttrs)
	}
	status, class := "aborted", "aborted"
	if key.code != 0 {
		status = strconv.Itoa(key.code)
		class = strconv.Itoa(key.code/100) + "xx"
	}
	service, method := attribute.String("service", key.service), attribute.String("method", key.method)
	v, _ := c.responses.LoadOrStore(key, responseAttrs{
		requests: metric.WithAttributeSet(attribute.NewSet(service, method, attribute.String("status", status))),
		duration: metric.WithAttributeSet(attribute.NewSet(service, method, attribute.String("status_class", class))),
	})
	return v.(responseAttrs)
}

func boundedMethod(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodConnect, http.MethodOptions, http.MethodTrace:
		return method
	default:
		return "OTHER"
	}
}
