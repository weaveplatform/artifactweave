package retention

import (
	"context"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/restore"
)

// MaxSmartRestoreFiles is the core limit under the name the HTTP adapter and
// the suites already use.
const MaxSmartRestoreFiles = restore.MaxSmartRestoreFiles

// SmartRestore admits a Smart Archiving package restore within the scope
// projectKey names.
func (m *Module) SmartRestore(ctx context.Context, projectKey string, req model.RestoreRequest) (model.ArchiveExecution, error) {
	//nolint:wrapcheck // the rule's errors are the module's; a wrap would change their text
	return m.restoreService().SmartRestore(ctx, projectKey, req)
}

// SearchArchivedPackages finds archived package versions in the caller's
// Smart Archiving scope.
func (m *Module) SearchArchivedPackages(
	ctx context.Context, projectKey string, q artapi.ArchivedPackageQuery,
) ([]artapi.ArchivedPackageVersion, error) {
	//nolint:wrapcheck // the rule's errors are the module's; a wrap would change their text
	return m.restoreService().SearchArchivedPackages(ctx, projectKey, q)
}

// GuardSmartRestoreReplay fences a keyed Smart restore before its replay.
func (m *Module) GuardSmartRestoreReplay(ctx context.Context) error {
	//nolint:wrapcheck // the rule's errors are the module's; a wrap would change their text
	return m.restoreService().GuardSmartRestoreReplay(ctx)
}

// AuthorizeSmartRestore makes the scope check SmartRestore makes first, for a
// keyed request's resource.
func (m *Module) AuthorizeSmartRestore(ctx context.Context, projectKey string) error {
	//nolint:wrapcheck // the rule's errors are the module's; a wrap would change their text
	return m.restoreService().AuthorizeSmartRestore(ctx, projectKey)
}

// ConfirmSmartRestoreReplay confirms the receipt points to a Smart restore in
// the scope the request names.
func (m *Module) ConfirmSmartRestoreReplay(ctx context.Context, projectKey string, id int64) error {
	//nolint:wrapcheck // the rule's errors are the module's; a wrap would change their text
	return m.restoreService().ConfirmSmartRestoreReplay(ctx, projectKey, id)
}
