package releaseshttp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	lifecyclegen "github.com/weaveplatform/artifactweave/internal/platform/gen/lifecycle"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/releases/core/authority"
	"github.com/weaveplatform/artifactweave/internal/releases/core/bundlev2"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// storedEnvelope answers the signature read with the bytes of the stored
// file. The generated response would decode and encode them again, and the
// bytes a signature was checked against are the ones a client must get.
type storedEnvelope []byte

func (e storedEnvelope) VisitGetBundleVersionSignatureResponse(w http.ResponseWriter) error {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(e); err != nil {
		return fmt.Errorf("write the release bundle envelope: %w", err)
	}
	return nil
}

// pathNotFound is the captured answer for a version whose signed statement
// is not stored (research 47, "Reads").
func pathNotFound(k model.VersionKey) error {
	return bundlev2.PathNotFound(k) //nolint:wrapcheck // the typed answer
}

// GetBundleVersionSignature returns the DSSE envelope stored for a version.
// Read on the bundle is asked before anything is looked up, so a caller
// without it gets the same refusal for a version that exists and one that
// does not.
func (a LifecycleAPI) GetBundleVersionSignature(
	ctx context.Context, req lifecyclegen.GetBundleVersionSignatureRequestObject,
) (lifecyclegen.GetBundleVersionSignatureResponseObject, error) {
	if a.Items == nil {
		return nil, apierror.ErrNotImplemented
	}
	repository, _ := a.scope(req.Params.Project, req.Params.RepositoryKey)
	key := model.VersionKey{Repository: repository, Name: req.Name, Version: req.Version}
	if err := a.allow(ctx, key, authority.Read); err != nil {
		return nil, apiError(ctx, err)
	}
	content, err := a.Items.Open(ctx, repository, key.ManifestPath())
	if errors.Is(err, kernel.ErrNotFound) {
		return nil, pathNotFound(key)
	}
	if err != nil {
		return nil, apiError(ctx, fmt.Errorf("open the envelope of %s: %w", key, err))
	}
	defer content.Close() //nolint:errcheck // a read-only stream
	envelope, err := io.ReadAll(content)
	if err != nil {
		return nil, apiError(ctx, fmt.Errorf("read the envelope of %s: %w", key, err))
	}
	return storedEnvelope(envelope), nil
}
