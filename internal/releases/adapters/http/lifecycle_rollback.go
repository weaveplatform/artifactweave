package releaseshttp

import (
	"context"
	"strconv"
	"time"

	lifecyclegen "github.com/weaveplatform/artifactweave/internal/platform/gen/lifecycle"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/releases/core/lifecycle"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// DeletePromotion removes one promotion with the files it placed: 200 with
// no body, and 204 for a request that sent async=false, which is what
// jfrog-client-go expects of each. The work is done before either.
//
// Delete on the bundle is asked before the creation time is looked at, so
// a caller without it learns nothing from the time's form either.
func (a LifecycleAPI) DeletePromotion(
	ctx context.Context, req lifecyclegen.DeletePromotionRequestObject,
) (lifecyclegen.DeletePromotionResponseObject, error) {
	if a.Promotions == nil {
		return nil, apierror.ErrNotImplemented
	}
	repository, _ := a.scope(req.Params.Project, req.Params.RepositoryKey)
	key := model.VersionKey{Repository: repository, Name: req.Name, Version: req.Version}
	if err := a.Promotions.MayDeletePromotion(ctx, key); err != nil {
		return nil, a.refused(ctx, err)
	}
	millis, err := strconv.ParseInt(req.Created, 10, 64)
	if err != nil {
		return nil, errNotANumber
	}
	if err := a.Promotions.DeletePromotion(ctx, key, time.UnixMilli(millis).UTC()); err != nil {
		return nil, a.refused(ctx, err)
	}
	if req.Params.Async != nil && !*req.Params.Async {
		return lifecyclegen.DeletePromotion204Response{}, nil
	}
	return lifecyclegen.DeletePromotion200Response{}, nil
}

// RollbackPromotion reverses the version's latest promotion: 201 for a
// request that sent async=false and 200 otherwise, with the same body and
// the work done before either. The stage is from_stage, or else
// from_environment; the body and its strategy are optional.
func (a LifecycleAPI) RollbackPromotion(
	ctx context.Context, req lifecyclegen.RollbackPromotionRequestObject,
) (lifecyclegen.RollbackPromotionResponseObject, error) {
	if a.Promotions == nil {
		return nil, apierror.ErrNotImplemented
	}
	params := req.Params
	repository, _ := a.scope(params.Project, params.RepositoryKey)
	in := lifecycle.RollbackRequest{
		Key:       model.VersionKey{Repository: repository, Name: req.Name, Version: req.Version},
		FromStage: httpkit.Deref(params.FromStage),
	}
	if in.FromStage == "" {
		in.FromStage = httpkit.Deref(params.FromEnvironment)
	}
	if req.Body != nil {
		in.OverwriteStrategy = string(httpkit.Deref(req.Body.OverwriteStrategy))
	}
	done, err := a.Promotions.RollbackPromotion(ctx, in)
	if err != nil {
		return nil, a.refused(ctx, err)
	}
	// Every member is present, the two a rollback to no stage leaves empty
	// included, as captured.
	out := lifecyclegen.PromotionRollback{
		RepositoryKey: &in.Key.Repository, ReleaseBundleName: &in.Key.Name, ReleaseBundleVersion: &in.Key.Version,
		RollbackFromEnvironment: &done.From, RollbackFromStage: &done.From,
		RollbackToEnvironment: &done.To, RollbackToStage: &done.To,
	}
	if params.Async != nil && !*params.Async {
		return lifecyclegen.RollbackPromotion201JSONResponse(out), nil
	}
	return lifecyclegen.RollbackPromotion200JSONResponse(out), nil
}
