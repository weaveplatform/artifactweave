package releaseshttp

import (
	"context"
	"errors"
	"net/http"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	lifecyclegen "github.com/weaveplatform/artifactweave/internal/platform/gen/lifecycle"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/releases/core/authority"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// tag sets a version's tag, or removes it when tag is empty. Read on the
// bundle is asked before anything is looked up, so a caller without it gets
// the same refusal for a version that exists and one that does not; the
// service then asks Annotate where it writes. A version in any status is
// tagged, a draft and a FAILED one too, as captured. unknown is the answer
// for a version that is not recorded, which the set and the removal word
// differently.
func (a LifecycleAPI) tag(
	ctx context.Context, project, repositoryKey *string, name, version, tag string,
	unknown func(model.VersionKey) string,
) (model.Version, error) {
	repository, _ := a.scope(project, repositoryKey)
	key := model.VersionKey{Repository: repository, Name: name, Version: version}
	if err := a.allow(ctx, key, authority.Read); err != nil {
		return model.Version{}, apiError(ctx, err)
	}
	v, err := a.Bundles.SetTag(ctx, key, tag)
	if errors.Is(err, kernel.ErrNotFound) {
		return v, apierror.New(http.StatusNotFound, unknown(key))
	}
	return v, apiError(ctx, err)
}

// The captured answers of a tag set and a tag removal for a version that
// is not recorded.
func tagNotSet(k model.VersionKey) string {
	return "Failed to update tag for Release Bundle, repository: " + k.Repository +
		", name: " + k.Name + ", version: " + k.Version
}

func tagNotRemoved(k model.VersionKey) string {
	return "Failed to remove tag for Release Bundle " + k.Repository + "/" + k.Name + "/" + k.Version
}

// SetBundleTag sets or replaces a version's tag; a tag that is null or
// empty removes it. The form of the tag is checked first, as a create's is.
// A member the body holds beside the tag, the client's exist among them, is
// not read.
func (a LifecycleAPI) SetBundleTag(
	ctx context.Context, req lifecyclegen.SetBundleTagRequestObject,
) (lifecyclegen.SetBundleTagResponseObject, error) {
	if a.Bundles == nil {
		return nil, apierror.ErrNotImplemented
	}
	if req.Body == nil {
		return nil, errMalformedJSON
	}
	tag := httpkit.Deref(req.Body.Tag)
	if err := checkTag(tag); err != nil {
		return nil, err
	}
	v, err := a.tag(ctx, req.Params.Project, req.Params.RepositoryKey, req.Name, req.Version, tag, tagNotSet)
	if err != nil {
		return nil, err
	}
	out := lifecyclegen.BundleTag{
		RepositoryKey: &v.Key.Repository, ReleaseBundleName: &v.Key.Name, ReleaseBundleVersion: &v.Key.Version,
	}
	if v.Tag != "" {
		out.Tag = &v.Tag
	}
	return lifecyclegen.SetBundleTag200JSONResponse(out), nil
}

// DeleteBundleTag removes a version's tag, and answers the same when it
// had none.
func (a LifecycleAPI) DeleteBundleTag(
	ctx context.Context, req lifecyclegen.DeleteBundleTagRequestObject,
) (lifecyclegen.DeleteBundleTagResponseObject, error) {
	if a.Bundles == nil {
		return nil, apierror.ErrNotImplemented
	}
	if _, err := a.tag(ctx, req.Params.Project, req.Params.RepositoryKey, req.Name, req.Version, "", tagNotRemoved); err != nil {
		return nil, err
	}
	return lifecyclegen.DeleteBundleTag204Response{}, nil
}
