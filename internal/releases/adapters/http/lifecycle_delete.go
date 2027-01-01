package releaseshttp

import (
	"context"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	lifecyclegen "github.com/weaveplatform/artifactweave/internal/platform/gen/lifecycle"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/releases/core/authority"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// deletedLimit is the default window of the deleted list, as captured.
const deletedLimit = 10

// errDeletedOrder is the captured refusal of an order the deleted list does
// not take.
var errDeletedOrder = badRequest("Supported values for the 'order_by' parameter include {deleted_at, name, version}")

// DeleteBundleVersion deletes a version. The caller's permission to delete
// the bundle is asked before anything is looked up, so a caller without it
// is refused for a present and an absent version alike. With async=false
// the version is gone when the 204 is sent; otherwise the answer is 200
// with no body, the version reads DELETING and the queue removes it.
//
// The body and is_remote_delete_by_distribution are not read, and the body
// does not reach the generated binding (BundleQuery): the capture answers a
// delete the same whatever its body holds. The delete from edges that a
// body with distribution_rules asks for is DST-03's branch, added here and
// not in the Deleter, and until then the version is deleted on this
// instance as for a request without one.
func (a LifecycleAPI) DeleteBundleVersion(
	ctx context.Context, req lifecyclegen.DeleteBundleVersionRequestObject,
) (lifecyclegen.DeleteBundleVersionResponseObject, error) {
	if a.Bundles == nil {
		return nil, apierror.ErrNotImplemented
	}
	repository, _ := a.scope(req.Params.Project, req.Params.RepositoryKey)
	k := model.VersionKey{Repository: repository, Name: req.Name, Version: req.Version}
	if err := a.allow(ctx, k, authority.Delete); err != nil {
		return nil, apiError(ctx, err)
	}
	wait := req.Params.Async != nil && !*req.Params.Async
	if err := a.Bundles.DeleteVersion(ctx, k, wait); err != nil {
		return nil, apiError(ctx, err)
	}
	if wait {
		return lifecyclegen.DeleteBundleVersion204Response{}, nil
	}
	return lifecyclegen.DeleteBundleVersion200Response{}, nil
}

// GetDeletedBundles lists the deleted versions of one storing repository
// that can still be restored, the newest deletion first unless the request
// orders them otherwise. It needs a user, and the list, its total and its
// window hold the entries that user may read: a user who may read none gets
// an empty list, since what was deleted says nothing the live list would
// not have.
func (a LifecycleAPI) GetDeletedBundles(
	ctx context.Context, req lifecyclegen.GetDeletedBundlesRequestObject,
) (lifecyclegen.GetDeletedBundlesResponseObject, error) {
	if a.Bundles == nil {
		return nil, apierror.ErrNotImplemented
	}
	p := req.Params
	repository, _ := a.scope(p.Project, p.RepositoryKey)
	var orderBy string
	switch httpkit.Deref(p.OrderBy) {
	case "", lifecyclegen.GetDeletedBundlesParamsOrderByDeletedAt:
		orderBy = port.OrderDeleted
	case lifecyclegen.GetDeletedBundlesParamsOrderByName:
		orderBy = port.OrderName
	case lifecyclegen.GetDeletedBundlesParamsOrderByVersion:
		orderBy = port.OrderVersion
	default:
		return nil, errDeletedOrder
	}
	w, err := window(p.Offset, p.Limit, deletedLimit)
	if err != nil {
		return nil, err
	}
	if _, err := kernel.RequireAuthenticated(ctx); err != nil {
		return nil, apiError(ctx, err)
	}
	deleted, total, err := a.Bundles.Deleted(ctx, repository, orderBy, httpkit.Deref(p.OrderAsc), w)
	if err != nil {
		return nil, apiError(ctx, err)
	}
	entries := make([]lifecyclegen.DeletedBundleSummary, 0, len(deleted))
	for _, d := range deleted {
		k := d.Version.Key
		entries = append(entries, lifecyclegen.DeletedBundleSummary{
			RepositoryKey: &k.Repository, ReleaseBundleName: &k.Name, ReleaseBundleVersion: &k.Version,
			DeletedBy: &d.DeletedBy, DeletedAt: httpkit.PtrTo(d.DeletedAt.UTC().Format(createdLayout)),
		})
	}
	return lifecyclegen.GetDeletedBundles200JSONResponse{
		ReleaseBundles: &entries, Total: &total, Limit: &w.Limit, Offset: &w.Offset,
	}, nil
}

// RestoreBundleVersion brings a deleted version back. It makes a live
// version, so the caller needs the permission to create the bundle, asked
// before anything is looked up: a caller without it is refused whether or
// not there is anything to restore. The answer carries the time the version
// was first created, as captured.
func (a LifecycleAPI) RestoreBundleVersion(
	ctx context.Context, req lifecyclegen.RestoreBundleVersionRequestObject,
) (lifecyclegen.RestoreBundleVersionResponseObject, error) {
	if a.Bundles == nil {
		return nil, apierror.ErrNotImplemented
	}
	repository, _ := a.scope(req.Params.Project, req.Params.RepositoryKey)
	k := model.VersionKey{Repository: repository, Name: req.Name, Version: req.Version}
	if err := a.allow(ctx, k, authority.Create); err != nil {
		return nil, apiError(ctx, err)
	}
	v, err := a.Bundles.Restore(ctx, k)
	if err != nil {
		return nil, apiError(ctx, err)
	}
	return lifecyclegen.RestoreBundleVersion201JSONResponse{
		RepositoryKey: &v.Key.Repository, ReleaseBundleName: &v.Key.Name, ReleaseBundleVersion: &v.Key.Version,
		Created: httpkit.PtrTo(v.Created.UTC().Format(createdLayout)),
	}, nil
}
