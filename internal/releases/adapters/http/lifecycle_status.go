package releaseshttp

import (
	"context"

	lifecyclegen "github.com/weaveplatform/artifactweave/internal/platform/gen/lifecycle"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/releases/core/authority"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// GetBundleVersionStatus returns a version's status, with what its creation
// reported when it has any message. Read on the bundle is asked first, so a
// caller without it gets the same refusal for a version that exists and one
// that does not.
func (a LifecycleAPI) GetBundleVersionStatus(
	ctx context.Context, req lifecyclegen.GetBundleVersionStatusRequestObject,
) (lifecyclegen.GetBundleVersionStatusResponseObject, error) {
	if a.Bundles == nil {
		return nil, apierror.ErrNotImplemented
	}
	repository, _ := a.scope(req.Params.Project, req.Params.RepositoryKey)
	key := model.VersionKey{Repository: repository, Name: req.Name, Version: req.Version}
	if err := a.allow(ctx, key, authority.Read); err != nil {
		return nil, apiError(ctx, err)
	}
	v, err := a.Bundles.Version(ctx, key)
	if err != nil {
		return nil, apiError(ctx, err)
	}
	status := string(v.Status)
	out := lifecyclegen.GetStatusResponse{Status: &status}
	switch {
	case v.Status == model.VersionDeleting:
		// The captured read of a DELETING version has the member, as null,
		// where the other statuses leave it out; and a FAILED version that
		// is being deleted does not tell its failure again.
		var none []lifecyclegen.EventMessage
		out.Messages = &none
	case len(v.Messages) > 0:
		messages := make([]lifecyclegen.EventMessage, 0, len(v.Messages))
		for _, text := range v.Messages {
			messages = append(messages, lifecyclegen.EventMessage{Text: &text})
		}
		out.Messages = &messages
	}
	return lifecyclegen.GetBundleVersionStatus200JSONResponse(out), nil
}
