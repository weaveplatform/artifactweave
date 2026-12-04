package port

import (
	"context"

	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
)

// ArchivedRestoreReader resolves bounded, exact restore selectors. The
// selected records belong to the supplied namespace and archive execution.
type ArchivedRestoreReader interface {
	RestoreItem(ctx context.Context, namespace, repository, fullPath string) (model.ArchivedItem, error)
	RestoreVersion(ctx context.Context, key ArchivedVersionKey, executionID int64, limit int) ([]model.ArchivedItem, error)
}
