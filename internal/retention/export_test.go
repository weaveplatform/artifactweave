package retention

import (
	"context"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

// RefreshRestoreCaller exposes the per-unit restore authority check.
func (m *Module) RefreshRestoreCaller(
	ctx context.Context, credential kernel.CredentialReference, execution model.ArchiveExecution,
) (context.Context, error) {
	return m.refreshRestoreCaller(ctx, credential, execution)
}
