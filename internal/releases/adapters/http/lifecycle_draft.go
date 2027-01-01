package releaseshttp

import (
	"context"
	"errors"
	"net/http"

	lifecyclegen "github.com/weaveplatform/artifactweave/internal/platform/gen/lifecycle"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/releases/core/authority"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev2"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// The captured refusals of an update and a finalize (research 47,
// "Drafts"). The one for add_sources is not in the form of the others: it
// is written as captured, single quotes and all.
var (
	errNoAddSources = apierror.New(http.StatusBadRequest, "Bad request: ['Missing or empty 'add_sources' field']")
	// An update without a name and without a version is told both in one
	// answer, the version first, as captured.
	errNoVersionNorName = apierror.New(http.StatusBadRequest,
		"Bad request: [`The 'release_bundle_version' must be non-null`, `The 'release_bundle_name' must be non-null`]")
	errNotUpdatable   = apierror.New(http.StatusForbidden, "Only draft Release Bundles can be updated")
	errNotFinalizable = apierror.New(http.StatusForbidden, "Only draft Release Bundles can be finalized")
)

// draftError maps a failure of an update or a finalize: notDraft for a
// version that is no draft, which each operation words its own way, and
// apiError's answer for the rest.
func draftError(ctx context.Context, err error, notDraft error) error {
	if errors.Is(err, bundlev2.ErrNotDraft) {
		return notDraft
	}
	return apiError(ctx, err)
}

// updateRequest checks the form of an update and returns the request the
// service takes. Nothing has been read or written when it refuses.
func (a LifecycleAPI) updateRequest(req lifecyclegen.UpdateBundleVersionRequestObject) (bundlev2.UpdateRequest, error) {
	body, params := req.Body, req.Params
	switch {
	case body == nil:
		return bundlev2.UpdateRequest{}, errMalformedJSON
	case body.ReleaseBundleName == "" && body.ReleaseBundleVersion == "":
		return bundlev2.UpdateRequest{}, errNoVersionNorName
	case body.ReleaseBundleName == "":
		return bundlev2.UpdateRequest{}, errNoName
	case body.ReleaseBundleVersion == "":
		return bundlev2.UpdateRequest{}, errNoVersion
	case body.AddSources == nil || len(*body.AddSources) == 0:
		return bundlev2.UpdateRequest{}, errNoAddSources
	}
	items, err := a.listedSources(*body.AddSources)
	if err != nil {
		return bundlev2.UpdateRequest{}, err
	}
	filters, err := sourceFilters(body.Filters)
	if err != nil {
		return bundlev2.UpdateRequest{}, err
	}
	manual := false
	if params.ConflictResolution != nil {
		switch *params.ConflictResolution {
		case lifecyclegen.UpdateBundleVersionParamsConflictResolutionAutomatic:
		case lifecyclegen.UpdateBundleVersionParamsConflictResolutionManual:
			manual = true
		default:
			return bundlev2.UpdateRequest{}, errBadResolution
		}
	}
	repository, project := a.scope(params.Project, params.RepositoryKey)
	return bundlev2.UpdateRequest{
		Key:     model.VersionKey{Repository: repository, Name: body.ReleaseBundleName, Version: body.ReleaseBundleVersion},
		Project: project, Items: items, Filters: filters, Manual: manual,
		// async and fail_fast default to true, dry_run to false, as a
		// create's.
		FailFast: params.FailFast == nil || *params.FailFast,
		DryRun:   params.DryRun != nil && *params.DryRun,
		Wait:     params.Async != nil && !*params.Async,
	}, nil
}

// UpdateBundleVersion adds the files of more sources to a draft. The form
// is checked first and the caller's permission to create the bundle next,
// before anything is looked up, so a caller without it gets the same
// refusal for a version that exists and one that does not. The signing
// header is not read: an update signs nothing, and JFrog answers 200 to one
// that names a pair it does not have.
func (a LifecycleAPI) UpdateBundleVersion(
	ctx context.Context, req lifecyclegen.UpdateBundleVersionRequestObject,
) (lifecyclegen.UpdateBundleVersionResponseObject, error) {
	if a.Bundles == nil {
		return nil, apierror.ErrNotImplemented
	}
	in, err := a.updateRequest(req)
	if err != nil {
		return nil, err
	}
	if err := a.allow(ctx, in.Key, authority.Create); err != nil {
		return nil, apiError(ctx, err)
	}
	v, added, err := a.Bundles.Update(ctx, in)
	if err != nil {
		return nil, draftError(ctx, err, errNotUpdatable)
	}
	body := lifecyclegen.UpdateBundleResponse{
		RepositoryKey: &v.Key.Repository, ReleaseBundleName: &v.Key.Name, ReleaseBundleVersion: &v.Key.Version,
		Draft: httpkit.PtrTo(true), Updated: httpkit.PtrTo(v.Updated.UTC().Format(createdLayout)),
	}
	// The count is in the answer of a request that waited, as captured, and
	// of a dry run, which is asked for nothing else.
	if in.Wait || in.DryRun {
		body.AddedArtifactsCount = &added
	}
	return lifecyclegen.UpdateBundleVersion200JSONResponse(body), nil
}

// FinalizeBundleVersion signs a draft and makes it final. The caller's
// permission to create the bundle is asked before anything is looked up, as
// an update's is. A body is not read: JFrog finalizes with {} and with none.
func (a LifecycleAPI) FinalizeBundleVersion(
	ctx context.Context, req lifecyclegen.FinalizeBundleVersionRequestObject,
) (lifecyclegen.FinalizeBundleVersionResponseObject, error) {
	if a.Bundles == nil {
		return nil, apierror.ErrNotImplemented
	}
	repository, _ := a.scope(req.Params.Project, req.Params.RepositoryKey)
	in := bundlev2.FinalizeRequest{
		Key:     model.VersionKey{Repository: repository, Name: req.Name, Version: req.Version},
		KeyName: httpkit.Deref(req.Params.XJFrogSigningKeyName),
		Wait:    req.Params.Async != nil && !*req.Params.Async,
	}
	if err := a.allow(ctx, in.Key, authority.Create); err != nil {
		return nil, apiError(ctx, err)
	}
	v, err := a.Bundles.FinalizeDraft(ctx, in)
	if err != nil {
		return nil, draftError(ctx, err, errNotFinalizable)
	}
	return lifecyclegen.FinalizeBundleVersion200JSONResponse(lifecyclegen.FinalizeBundleResponse{
		RepositoryKey: &v.Key.Repository, ReleaseBundleName: &v.Key.Name, ReleaseBundleVersion: &v.Key.Version,
		Updated: httpkit.PtrTo(v.Updated.UTC().Format(createdLayout)),
	}), nil
}
