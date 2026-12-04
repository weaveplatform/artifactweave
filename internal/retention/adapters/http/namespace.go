package retentionhttp

import (
	"context"
	"fmt"
	"net/http"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	artgen "github.com/weaveplatform/artifactweave/internal/platform/gen/artifactory"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

// ArchiveAPI serves the archive namespace to platform administrators.
type ArchiveAPI struct {
	NamespaceID func(context.Context) (string, error)
}

// GetNamespace returns the persisted namespace used in archived paths.
func (s ArchiveAPI) GetNamespace(ctx context.Context, _ artgen.GetNamespaceRequestObject) (artgen.GetNamespaceResponseObject, error) {
	if _, err := kernel.RequireAdmin(ctx); err != nil {
		return nil, fmt.Errorf("get archive namespace: %w", err)
	}
	if s.NamespaceID == nil {
		return nil, apierror.New(http.StatusInternalServerError, "archive namespace lookup unavailable")
	}
	id, err := s.NamespaceID(ctx)
	if err != nil {
		httpkit.NoteCause(ctx, err)
		return nil, apierror.New(http.StatusInternalServerError, "internal error")
	}
	return artgen.GetNamespace200JSONResponse{JfrogColdStorageNamespaceId: &id}, nil
}
