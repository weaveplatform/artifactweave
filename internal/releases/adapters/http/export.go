package releaseshttp

import (
	"context"

	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	distributiongen "github.com/weaveplatform/artifactweave/internal/platform/gen/distribution"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/middleware"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev1"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// Export and import are an administrator's, on both services: decision
// 0023 names no other permission for them (baseline rule 10).

func (s DistributionAPI) exporter(ctx context.Context) (*bundlev1.Exporter, error) {
	if s.Exports == nil {
		return nil, apierror.ErrNotImplemented
	}
	if err := adminOnly(ctx); err != nil {
		return nil, err
	}
	return s.Exports, nil
}

func importer(ctx context.Context, im *bundlev1.Importer) (*bundlev1.Importer, error) {
	if im == nil {
		return nil, apierror.ErrNotImplemented
	}
	if err := adminOnly(ctx); err != nil {
		return nil, err
	}
	return im, nil
}

// ExportReleaseBundleV1Version starts the export of a signed version and
// answers 202. X-GPG-PASSPHRASE is accepted and unused: the archive carries
// the signature the version was signed with, so nothing is signed again
// [I].
func (s DistributionAPI) ExportReleaseBundleV1Version(
	ctx context.Context, req distributiongen.ExportReleaseBundleV1VersionRequestObject,
) (distributiongen.ExportReleaseBundleV1VersionResponseObject, error) {
	e, err := s.exporter(ctx)
	if err != nil {
		return nil, err
	}
	if err := e.Start(ctx, req.ReleaseBundleName, req.ReleaseBundleVersion); err != nil {
		return nil, apiError(ctx, err)
	}
	return distributiongen.ExportReleaseBundleV1Version202Response{}, nil
}

// GetExportedReleaseBundleV1Status answers the version's export status,
// NOT_EXPORTED when it has none.
func (s DistributionAPI) GetExportedReleaseBundleV1Status(
	ctx context.Context, req distributiongen.GetExportedReleaseBundleV1StatusRequestObject,
) (distributiongen.GetExportedReleaseBundleV1StatusResponseObject, error) {
	e, err := s.exporter(ctx)
	if err != nil {
		return nil, err
	}
	st, err := e.Status(ctx, req.ReleaseBundleName, req.ReleaseBundleVersion)
	if err != nil {
		return nil, apiError(ctx, err)
	}
	return distributiongen.GetExportedReleaseBundleV1Status200JSONResponse{
		Status: httpkit.PtrTo(distributiongen.GetExportedReleaseBundleV1Status200JSONResponseBodyStatus(st)),
	}, nil
}

// DeleteExportedReleaseBundleV1File removes the version's archive and
// export record, answering 200 whether or not there was one.
func (s DistributionAPI) DeleteExportedReleaseBundleV1File(
	ctx context.Context, req distributiongen.DeleteExportedReleaseBundleV1FileRequestObject,
) (distributiongen.DeleteExportedReleaseBundleV1FileResponseObject, error) {
	e, err := s.exporter(ctx)
	if err != nil {
		return nil, err
	}
	if err := e.Delete(ctx, req.ReleaseBundleName, req.ReleaseBundleVersion); err != nil {
		return nil, apiError(ctx, err)
	}
	return distributiongen.DeleteExportedReleaseBundleV1File200Response{}, nil
}

// ImportReleaseBundleV1Version imports an archive from the import
// directory synchronously and answers 200 with what it imported, or with
// dry_run what it validated.
func (s DistributionAPI) ImportReleaseBundleV1Version(
	ctx context.Context, req distributiongen.ImportReleaseBundleV1VersionRequestObject,
) (distributiongen.ImportReleaseBundleV1VersionResponseObject, error) {
	im, err := importer(ctx, s.Imports)
	if err != nil {
		return nil, err
	}
	got, err := im.Import(ctx, req.Params.FileName, httpkit.Deref(req.Params.DryRun))
	if err != nil {
		return nil, apiError(ctx, err)
	}
	return distributiongen.ImportReleaseBundleV1Version200JSONResponse{Message: httpkit.PtrTo(got.Message())}, nil
}

// ImportReleaseBundleVersion starts an import and answers 202: of the
// archive sent as an application/octet-stream body, spooled into the
// import directory within the management body limit, or of the file
// file_name names there.
func (s ReleaseBundlesAPI) ImportReleaseBundleVersion(
	ctx context.Context, req artgen.ImportReleaseBundleVersionRequestObject,
) (artgen.ImportReleaseBundleVersionResponseObject, error) {
	im, err := importer(ctx, s.Imports)
	if err != nil {
		return nil, err
	}
	dryRun := httpkit.Deref(req.Params.DryRun)
	switch {
	case req.Body != nil:
		_, err = im.StartUpload(ctx, req.Body, middleware.ManagementLimit(s.ManagementBodyLimit), dryRun)
	case req.Params.FileName != nil:
		_, err = im.Start(ctx, *req.Params.FileName, dryRun)
	default:
		return nil, httpkit.BadRequestf("send the archive as the body or name it with file_name")
	}
	if err != nil {
		return nil, apiError(ctx, err)
	}
	return artgen.ImportReleaseBundleVersion202JSONResponse{}, nil
}

// GetReleaseBundleVersionImportStatus answers an import's status, with the
// reason a FAILED import failed in message [I], and NOT_EXPORTED for a
// version no import was started for.
func (s ReleaseBundlesAPI) GetReleaseBundleVersionImportStatus(
	ctx context.Context, req artgen.GetReleaseBundleVersionImportStatusRequestObject,
) (artgen.GetReleaseBundleVersionImportStatusResponseObject, error) {
	im, err := importer(ctx, s.Imports)
	if err != nil {
		return nil, err
	}
	if f := req.Params.Format; f != nil && !f.Valid() {
		return nil, httpkit.BadRequestf("format %q is not json", *f)
	}
	st, msg, err := im.Status(ctx, req.Name, req.Version)
	if err != nil {
		return nil, apiError(ctx, err)
	}
	out := artgen.GetReleaseBundleVersionImportStatus200JSONResponse{
		Status: httpkit.PtrTo(artgen.GetReleaseBundleVersionImportStatus200JSONResponseBodyStatus(st)),
	}
	if st == model.ImportFailed && msg != "" {
		out.Message = httpkit.PtrTo(msg)
	}
	return out, nil
}
