package releases

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/releases/core/authority"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// errNotCompleted refuses a property change on the signed statement of a
// version that is not COMPLETED. The words are artifactweave's (research
// 47, "Artifactweave choices").
var errNotCompleted = apierror.New(http.StatusBadRequest,
	"Properties can be set only on a completed Release Bundle version")

// manifestAnnotations binds the artifacts module's ManifestAnnotations: it
// decides a client's property change on a version's signed statement by
// the release bundle permissions, which the artifacts module does not know.
type manifestAnnotations struct {
	store     port.Store
	authority authority.Authority
}

// AllowAnnotation is asked by the storage API before it looks the file up
// and again inside its transaction. Read is asked first, of the request's
// decider, so a caller without it learns nothing of the version; then the
// version must be recorded and COMPLETED, a FAILED one and a draft being
// as absent as their statement is; and
// last Annotate is asked of the caller's authority as it is now, as every
// write of a bundle asks its permission.
func (b manifestAnnotations) AllowAnnotation(ctx context.Context, repository, name, version string) error {
	k := model.VersionKey{Repository: repository, Name: name, Version: version}
	if err := b.authority.Allow(ctx, k, authority.Read); err != nil {
		return err //nolint:wrapcheck // the typed refusal carries its status
	}
	v, err := b.store.Versions().Get(ctx, k)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return kernel.ErrNotFound
	case err != nil:
		return fmt.Errorf("read release bundle %s: %w", k, err)
	case v.Status == model.VersionFailed || v.Status == model.VersionDraft:
		// Neither has a signed statement: the path is not there, as
		// captured for a draft.
		return kernel.ErrNotFound
	case v.Status != model.VersionCompleted:
		return errNotCompleted
	}
	return b.authority.AllowCurrent(ctx, k, authority.Annotate) //nolint:wrapcheck // as above
}

// ManifestAnnotations returns the decision of a client's property change
// on a release bundle v2 version's signed statement, for the artifacts
// module's storage API.
func (m *Module) ManifestAnnotations() artifactsapi.ManifestAnnotations {
	return manifestAnnotations{store: m.deps.Store, authority: m.authority()}
}
