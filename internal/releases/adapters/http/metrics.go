package releaseshttp

import (
	"bytes"
	"context"
	"net/http"
	"strings"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	distributiongen "github.com/weaveplatform/artifactweave/internal/platform/gen/distribution"
	"github.com/weaveplatform/artifactweave/internal/platform/observe"
)

// GetOpenMetricsForDistribution serves the process's Distribution families.
func (s DistributionAPI) GetOpenMetricsForDistribution(
	ctx context.Context,
	_ distributiongen.GetOpenMetricsForDistributionRequestObject,
) (distributiongen.GetOpenMetricsForDistributionResponseObject, error) {
	p, err := kernel.RequireAuthenticated(ctx)
	if err != nil {
		return nil, err //nolint:wrapcheck // typed refusal
	}
	d, ok := accessapi.DeciderFrom(ctx)
	if !ok {
		if s.Authorizer == nil {
			return nil, kernel.ErrForbidden
		}
		d, err = s.Authorizer.For(ctx, p)
		if err != nil {
			return nil, apiError(ctx, err)
		}
	}
	if !d.System("metrics", kernel.ScopeRead) {
		return nil, kernel.ErrForbidden
	}
	if s.Telemetry == nil || !s.Telemetry.Enabled() {
		return distributionMetricsText(nil), nil
	}
	var buf bytes.Buffer
	if err := s.Telemetry.WriteText(ctx, &buf, func(name string) bool { return strings.HasPrefix(name, "jfds_") }); err != nil {
		return nil, apiError(ctx, err)
	}
	return distributionMetricsText(buf.Bytes()), nil
}

// The generated text visitor omits the exposition version and charset.
type distributionMetricsText []byte

func (text distributionMetricsText) VisitGetOpenMetricsForDistributionResponse(w http.ResponseWriter) error {
	w.Header().Set("Content-Type", observe.ContentType)
	w.WriteHeader(http.StatusOK)
	_, err := w.Write(text)
	return err //nolint:wrapcheck // response already committed
}
