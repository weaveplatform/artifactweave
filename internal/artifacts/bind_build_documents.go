package artifacts

import (
	"context"
	"fmt"
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
)

// buildDocuments is BuildDocuments over the store: a run's build-info
// document, read without a caller, for the workers module's
// AFTER_BUILD_INFO_SAVE input (HOOK-07).
type buildDocuments struct {
	store Store
}

// Document returns the stored document of the run, and its build-info
// repository; kernel.ErrNotFound when the run is gone.
func (r buildDocuments) Document(
	ctx context.Context, projectKey, name, number string, started time.Time,
) ([]byte, string, error) {
	b, err := r.store.Builds().Get(ctx, projectKey, name, number, started)
	if err != nil {
		return nil, "", fmt.Errorf("build %s/%s: %w", name, number, err)
	}
	return b.Document, model.BuildInfoRepo(projectKey), nil
}
