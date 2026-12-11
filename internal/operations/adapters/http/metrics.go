package operationshttp

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"strings"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/observe"
)

// MetricsAPI serves the Artifactory full metrics scrape.
type MetricsAPI struct {
	telemetry  *observe.Telemetry
	authorizer accessapi.Authorizer
	log        *slog.Logger
}

// NewMetrics binds the scrape to its runtime telemetry and authorization provider.
func NewMetrics(t *observe.Telemetry, az accessapi.Authorizer, log *slog.Logger) *MetricsAPI {
	if log == nil {
		log = slog.Default()
	}
	return &MetricsAPI{telemetry: t, authorizer: az, log: log}
}

// GetOpenMetricsForArtifactory collects authorized metrics into a complete response.
func (s MetricsAPI) GetOpenMetricsForArtifactory(
	ctx context.Context,
	_ artgen.GetOpenMetricsForArtifactoryRequestObject,
) (artgen.GetOpenMetricsForArtifactoryResponseObject, error) {
	p, err := kernel.RequireAuthenticated(ctx)
	if err != nil {
		return nil, err //nolint:wrapcheck // a typed HTTP refusal
	}
	d, ok := accessapi.DeciderFrom(ctx)
	if !ok {
		if s.authorizer == nil {
			return nil, kernel.ErrForbidden
		}
		d, err = s.authorizer.For(ctx, p)
		if err != nil {
			return nil, s.failure(ctx, "evaluate metrics permissions", err)
		}
	}
	if !d.System("metrics", kernel.ScopeRead) {
		return nil, kernel.ErrForbidden
	}
	if s.telemetry == nil || !s.telemetry.Enabled() {
		return metricsText(nil), nil
	}
	var buf bytes.Buffer
	if err := s.telemetry.WriteText(ctx, &buf, func(name string) bool { return !strings.HasPrefix(name, "jfds_") }); err != nil {
		return nil, s.failure(ctx, "collect Artifactory metrics", err)
	}
	return metricsText(buf.Bytes()), nil
}

func (s *MetricsAPI) failure(ctx context.Context, message string, err error) error {
	s.log.ErrorContext(ctx, message, "request_id", httpkit.RequestIDFrom(ctx), "error", err)
	return apierror.New(http.StatusInternalServerError, "internal error")
}

// The generated text visitor omits the exposition version and charset.
type metricsText []byte

func (text metricsText) VisitGetOpenMetricsForArtifactoryResponse(w http.ResponseWriter) error {
	w.Header().Set("Content-Type", observe.ContentType)
	w.WriteHeader(http.StatusOK)
	_, err := w.Write(text)
	return err //nolint:wrapcheck // the response has been committed
}
