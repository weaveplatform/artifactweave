package upstream

import (
	"context"
	"errors"
	"net"
	"net/http"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote"
	"github.com/weaveplatform/artifactweave/internal/platform/outbound"
)

type exchangeMetrics struct {
	recorder *remote.Recorder
	repo     attribute.KeyValue
	proxy    bool
}

type measuredTransport struct {
	exchangeMetrics
	next http.RoundTripper
}

func (x exchangeMetrics) forward(next outbound.Transport) outbound.Transport {
	x.proxy = true
	return x.pool(next)
}

func (x exchangeMetrics) pool(next outbound.Transport) outbound.Transport {
	if x.recorder == nil {
		return next
	}
	return measuredTransport{x, next}
}

func (x measuredTransport) CloseIdleConnections() {
	if pool, ok := x.next.(outbound.Transport); ok {
		pool.CloseIdleConnections()
	}
}

func (x measuredTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	attrs := metric.WithAttributes(x.repo)
	x.recorder.Active.Add(ctx, 1, attrs)
	defer x.recorder.Active.Add(ctx, -1, attrs)
	start := time.Now()
	res, err := x.next.RoundTrip(req)
	if x.proxy && err == nil && res.StatusCode == http.StatusProxyAuthRequired {
		return res, nil
	}
	x.recorder.Duration.Record(ctx, time.Since(start).Seconds(), attrs)
	x.recorder.Requests.Add(ctx, 1, metric.WithAttributes(x.repo, attribute.String("outcome", requestOutcome(res, err))))
	return res, err //nolint:wrapcheck // keep net/http error classifications
}

func requestOutcome(res *http.Response, err error) string {
	if err != nil {
		var timeout net.Error
		switch {
		case errors.Is(err, context.Canceled):
			return "cancelled"
		case errors.Is(err, context.DeadlineExceeded), errors.As(err, &timeout) && timeout.Timeout():
			return "timeout"
		}
	} else if res != nil {
		switch res.StatusCode / 100 {
		case 2:
			return "2xx"
		case 3:
			return "3xx"
		case 4:
			return "4xx"
		case 5:
			return "5xx"
		}
	}
	return "error"
}

func measureExchanges(next http.RoundTripper, recorder *remote.Recorder, key string) http.RoundTripper {
	if recorder == nil {
		return next
	}
	x := exchangeMetrics{recorder: recorder, repo: attribute.String("repo", key)}
	if secure, ok := next.(*secureTransport); ok {
		// A secure hop can try several approved addresses or answer a
		// challenge. Count at the transport selected for each attempt.
		secure.metrics = x
		return secure
	}
	return measuredTransport{x, next}
}
