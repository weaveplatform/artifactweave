package retentionhttp

import (
	"context"
	"errors"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/idempotency"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

// SearchPackageArchives lists archived package versions in the caller's
// Smart Archiving scope, in one page.
func (s ArchiveRestoreAPI) SearchPackageArchives(
	ctx context.Context, req artgen.SearchPackageArchivesRequestObject,
) (artgen.SearchPackageArchivesResponseObject, error) {
	if _, err := kernel.RequireAuthenticated(ctx); err != nil {
		return nil, restoreError(ctx, err)
	}
	if req.Body == nil {
		return nil, httpkit.BadRequestf("a package archive search is required")
	}
	if s.Search == nil {
		return nil, restoreError(ctx, kernel.ErrStore)
	}
	b := req.Body
	versions, err := s.Search(ctx, httpkit.Deref(req.Params.ProjectKey), artapi.ArchivedPackageQuery{
		PackageType: b.PackageType, Repositories: httpkit.Deref(b.Repositories), Name: httpkit.Deref(b.Name),
		Version: b.Version, TimeFrom: b.ArchiveTimeFrom, TimeTo: b.ArchiveTimeTo,
	})
	if err != nil {
		return nil, searchError(ctx, err)
	}
	out := artgen.SearchPackageArchives200JSONResponse{Results: make([]artgen.ArchivePackageSearchResult, 0, len(versions))}
	for _, v := range versions {
		out.Results = append(out.Results, artgen.ArchivePackageSearchResult{
			ManifestName: v.ManifestName, PackageType: v.PackageType, PackageName: v.Name, Version: v.Version,
			OriginalRepository: v.Repository, ArchivingTime: v.ArchiveTime.UnixMilli(),
		})
	}
	out.Range.EndPos, out.Range.Total = len(out.Results), len(out.Results)
	return out, nil
}

// searchError answers a refused search with its validation message alone,
// which is the PackageArchiveSearchCriteria.validate wording clients see.
func searchError(ctx context.Context, err error) error {
	if refused, ok := errors.AsType[*artapi.ArchivedPackageQueryError](err); ok {
		return httpkit.BadRequestf("%s", refused.Message)
	}
	return restoreError(ctx, err)
}

// RestoreArchivedPackages admits a Smart Archiving package restore and answers
// its run summary ID.
func (s ArchiveRestoreAPI) RestoreArchivedPackages(
	ctx context.Context, req artgen.RestoreArchivedPackagesRequestObject,
) (artgen.RestoreArchivedPackagesResponseObject, error) {
	if _, err := kernel.RequireAuthenticated(ctx); err != nil {
		return nil, restoreError(ctx, err)
	}
	if req.Body == nil {
		return nil, httpkit.BadRequestf("a package restore request is required")
	}
	if s.Smart == nil {
		return nil, restoreError(ctx, artapi.ErrColdTierUnavailable)
	}
	b := req.Body
	e, err := s.Smart(ctx, httpkit.Deref(req.Params.ProjectKey), model.RestoreRequest{
		Type: model.RestorePackage, ManifestPaths: b.ManifestPaths, ToOriginal: httpkit.Deref(b.RestoreToOriginal),
		FallbackPath: httpkit.Deref(b.FallbackDestinationPath), NewPath: httpkit.Deref(b.NewDestinationPath),
	})
	if err != nil {
		return nil, restoreError(ctx, err)
	}
	idempotency.Report(ctx, e.ID)
	return smartRestoreAccepted(e.ID), nil
}

func smartRestoreAccepted(id int64) artgen.RestoreArchivedPackages200JSONResponse {
	return artgen.RestoreArchivedPackages200JSONResponse{ResponseMessage: restoreInitialized, RunSummaryId: int(id)}
}
