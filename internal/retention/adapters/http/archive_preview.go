package retentionhttp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/retention/core/archive"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

const archiveModelPreviewPath = "/artifactory/api/retention/archive/policies/preview"

// ArchivePreviewAPI serves conversion and saved or unsaved archive policy previews.
type ArchivePreviewAPI struct {
	Selector *archive.Selector
	Policies *archive.Policies
}

// KeepsArchivePreviewBody retains the model as submitted, including unknown
// criteria keys and trailing data that the generated binder cannot report.
func KeepsArchivePreviewBody(r *http.Request) bool {
	return r.Method == http.MethodPost && r.URL.Path == archiveModelPreviewPath
}

// ConvertSearchCriteriaToAql turns text/plain JSON form text into an AQL query.
func (s ArchivePreviewAPI) ConvertSearchCriteriaToAql(
	ctx context.Context, req artgen.ConvertSearchCriteriaToAqlRequestObject,
) (artgen.ConvertSearchCriteriaToAqlResponseObject, error) {
	if _, err := kernel.RequireAdmin(ctx); err != nil {
		return nil, err //nolint:wrapcheck // the router renders the legacy authorization error
	}
	if req.Body == nil {
		return nil, httpkit.BadRequestf("an archive search criteria form is required")
	}
	query, err := archive.ConvertForm([]byte(*req.Body))
	if err != nil {
		return nil, archivePreviewError(ctx, err)
	}
	return artgen.ConvertSearchCriteriaToAql200JSONResponse(query), nil
}

// PreviewArchivePolicyByModel counts the selected hot items without writing
// a policy, allocating an execution or accessing either blob tier.
func (s ArchivePreviewAPI) PreviewArchivePolicyByModel(
	ctx context.Context, req artgen.PreviewArchivePolicyByModelRequestObject,
) (artgen.PreviewArchivePolicyByModelResponseObject, error) {
	if _, err := kernel.RequireAdmin(ctx); err != nil {
		return nil, err //nolint:wrapcheck // the router renders the legacy authorization error
	}
	if req.Body == nil {
		return nil, httpkit.BadRequestf("an archive policy model is required")
	}
	raw := httpkit.RawBody(ctx)
	if raw == nil {
		var err error
		raw, err = json.Marshal(req.Body)
		if err != nil {
			return nil, archivePreviewError(ctx, err)
		}
	}
	if s.Selector == nil {
		err := apierror.New(http.StatusServiceUnavailable, "archive preview is unavailable")
		err.RetryAfterSeconds = 1
		return nil, err
	}
	estimate, err := s.Selector.Preview(ctx, model.ArchivePolicy{
		Family: model.ArchiveRetentionV1, Criteria: raw,
	}, time.Time{})
	if err != nil {
		return nil, archivePreviewError(ctx, err)
	}
	return artgen.PreviewArchivePolicyByModel200JSONResponse{
		Count: &estimate.Count, TotalSize: &estimate.TotalSize,
	}, nil
}

// PreviewArchivePolicyByKey estimates a saved legacy policy without admitting a run.
func (s ArchivePreviewAPI) PreviewArchivePolicyByKey(
	ctx context.Context, req artgen.PreviewArchivePolicyByKeyRequestObject,
) (artgen.PreviewArchivePolicyByKeyResponseObject, error) {
	if s.Policies == nil {
		return nil, apierror.ErrNotImplemented
	}
	if s.Selector == nil {
		err := apierror.New(http.StatusServiceUnavailable, "archive preview is unavailable")
		err.RetryAfterSeconds = 1
		return nil, err
	}
	estimate, err := s.Policies.PreviewLegacy(ctx, req.PolicyKey, *s.Selector)
	if err != nil {
		if errors.Is(err, kernel.ErrInvalid) || errors.Is(err, kernel.ErrConflict) {
			return nil, archivePreviewError(ctx, err)
		}
		return nil, archivePolicyError(ctx, err)
	}
	return artgen.PreviewArchivePolicyByKey200JSONResponse{Count: &estimate.Count, TotalSize: &estimate.TotalSize}, nil
}

func archivePreviewError(ctx context.Context, err error) error {
	switch {
	case errors.Is(err, kernel.ErrInvalid):
		return httpkit.BadRequestf("%s", err)
	case errors.Is(err, kernel.ErrConflict):
		httpkit.NoteCause(ctx, err)
		retry := apierror.New(http.StatusServiceUnavailable, "archive selection changed, retry preview")
		retry.RetryAfterSeconds = 1
		return retry
	default:
		httpkit.NoteCause(ctx, err)
		return apierror.New(http.StatusInternalServerError, "internal error")
	}
}
