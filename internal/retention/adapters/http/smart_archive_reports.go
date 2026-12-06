package retentionhttp

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/retention/core/archive"
)

const smartArchiveReportPageSize = 100

func smartArchiveReportError(ctx context.Context, err error) error {
	if errors.Is(err, kernel.ErrNotFound) {
		return apierror.New(http.StatusNotFound, "Smart archive run or report not found")
	}
	return archivePolicyError(ctx, err)
}

// ViewSmartArchivingPolicyRunSummaryReport returns the requested archive run's
// durable status, progress and admitted configuration.
func (s SmartArchiveRunsAPI) ViewSmartArchivingPolicyRunSummaryReport(
	ctx context.Context, req artgen.ViewSmartArchivingPolicyRunSummaryReportRequestObject,
) (artgen.ViewSmartArchivingPolicyRunSummaryReportResponseObject, error) {
	if s.Runs == nil {
		return nil, apierror.ErrNotImplemented
	}
	if req.Params.TriggerId <= 0 {
		return nil, httpkit.BadRequestf("triggerId must be positive")
	}
	summary, err := s.Runs.SmartSummary(ctx, int64(req.Params.TriggerId))
	if err != nil {
		return nil, smartArchiveReportError(ctx, err)
	}
	body, err := smartArchiveSummary(summary.Run, summary.Policy, summary.ObservedAt)
	if err != nil {
		return nil, smartArchiveReportError(ctx, err)
	}
	return artgen.ViewSmartArchivingPolicyRunSummaryReport200JSONResponse(body), nil
}

// DownloadSmartArchivingPolicyRunReport streams a finished run's exact
// outcomes. The first authorization and page read precede the HTTP status.
func (s SmartArchiveRunsAPI) DownloadSmartArchivingPolicyRunReport(
	ctx context.Context, req artgen.DownloadSmartArchivingPolicyRunReportRequestObject,
) (artgen.DownloadSmartArchivingPolicyRunReportResponseObject, error) {
	if s.Runs == nil {
		return nil, apierror.ErrNotImplemented
	}
	key, id := req.Params.PolicyKey, int64(req.Params.RunId)
	if len(strings.TrimSpace(key)) < 3 || id <= 0 {
		return nil, httpkit.BadRequestf("a policyKey and positive runId are required")
	}
	readPage := func(ctx context.Context, after string) (archive.SmartReportPage, error) {
		return s.Runs.SmartOutcomes(
			ctx,
			key,
			id,
			kernel.Page{Limit: smartArchiveReportPageSize, After: after},
		) //nolint:wrapcheck // retain the cause if a started transfer must abort
	}
	first, err := readPage(ctx, "")
	if err != nil {
		return nil, smartArchiveReportError(ctx, err)
	}
	return smartArchiveCSVResponse{ctx: ctx, runID: id, first: first, readPage: readPage}, nil
}
