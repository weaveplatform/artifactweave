package bundlev2

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/releases/core/authority"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// errNotAnnotatable refuses a property change on the signed statement of a
// version that is not COMPLETED. The words are artifactweave's (research
// 47, "Artifactweave choices").
var errNotAnnotatable = apierror.New(http.StatusBadRequest,
	"Properties can be set only on a completed Release Bundle version")

// ManifestAnnotations decides a client's property change on a version's
// signed statement by the release bundle permissions, which the artifacts
// module does not know: it is that module's ManifestAnnotations port.
type ManifestAnnotations struct {
	Store     port.Store
	Authority authority.Authority
}

// AllowAnnotation is asked by the storage API before it looks the file up
// and again inside its transaction. Read is asked first, of the request's
// decider, so a caller without it learns nothing of the version; then the
// version must be recorded and COMPLETED, a FAILED one and a draft being
// as absent as their statement is; and last Annotate is asked of the
// caller's authority as it is now, as every write of a bundle asks its
// permission.
func (b ManifestAnnotations) AllowAnnotation(ctx context.Context, repository, name, version string) error {
	k := model.VersionKey{Repository: repository, Name: name, Version: version}
	if err := b.Authority.Allow(ctx, k, authority.Read); err != nil {
		return err //nolint:wrapcheck // the typed refusal carries its status
	}
	v, err := b.Store.Versions().Get(ctx, k)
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
		return errNotAnnotatable
	}
	return b.Authority.AllowCurrent(ctx, k, authority.Annotate) //nolint:wrapcheck // as above
}
