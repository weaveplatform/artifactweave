package retention

import (
	"context"
	"fmt"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/restore"
)

// restoreService binds the restore rules to this module's dependencies. It
// never fails: a store without restore plans leaves Service.Store nil, and
// each rule refuses where it would first need a plan, which keeps the
// authority and request refusals ahead of that one.
func (m *Module) restoreService() restore.Service {
	d := m.deps
	store, _ := d.Store.(restore.Store)
	s := restore.Service{
		Store: store, Restorer: d.ArchiveRestorer, Planner: d.ArchiveRestorer, ColdAvailable: d.ColdBlobs != nil,
		Records: d.Store, NamespaceID: m.NamespaceID, Callers: d.callers(),
		Projects: d.Access.Projects, ArchivedPackages: d.ArchivedPackages,
	}
	// The worker refreshes through the same rule admission uses.
	s.Refresh = s.RefreshCaller
	return s
}

func (m *Module) refreshRestoreCaller(
	ctx context.Context, credential kernel.CredentialReference, execution model.ArchiveExecution,
) (context.Context, error) {
	//nolint:wrapcheck // the rule's errors are the module's; a wrap would change their text
	return m.restoreService().RefreshCaller(ctx, credential, execution)
}

// RegisterRestoreWork binds the restore queue kind before starting workers.
func (m *Module) RegisterRestoreWork(queue *work.Queue) error {
	if m.deps.ArchiveRestorer == nil || m.deps.ColdBlobs == nil {
		// Keep accepted work durable if the operator temporarily disables
		// cold storage. It becomes eligible when the tier returns.
		return nil
	}
	service := m.restoreService()
	if err := service.Ready(); err != nil {
		return err //nolint:wrapcheck // the refusal already names the missing persistence
	}
	if err := queue.Handle(restore.WorkKind, service.Execute); err != nil {
		return fmt.Errorf("register archive restore worker: %w", err)
	}
	return nil
}

// LegacyRestore admits a cold storage restore under the current platform admin.
func (m *Module) LegacyRestore(ctx context.Context, req model.RestoreRequest) (model.ArchiveExecution, error) {
	//nolint:wrapcheck // the rule's errors are the module's; a wrap would change their text
	return m.restoreService().LegacyRestore(ctx, req)
}

// RestoreHistory returns restore executions independently of the blob tiers.
func (m *Module) RestoreHistory(ctx context.Context, from, to time.Time) (*kernel.Pages[model.ArchiveExecution], error) {
	//nolint:wrapcheck // the rule's errors are the module's; a wrap would change their text
	return m.restoreService().RestoreHistory(ctx, from, to)
}

// RestoreFailures returns why each failed unit of a restore failed, for the
// restore history (#2297).
func (m *Module) RestoreFailures(ctx context.Context, id int64) ([]restore.FailedUnit, error) {
	//nolint:wrapcheck // the rule's errors are the module's; a wrap would change their text
	return m.restoreService().RestoreFailures(ctx, id)
}

// GuardLegacyRestoreReplay refreshes the platform administrator within the
// receipt transaction, before the replay claim or any restore locks.
func (m *Module) GuardLegacyRestoreReplay(ctx context.Context) error {
	//nolint:wrapcheck // the rule's errors are the module's; a wrap would change their text
	return m.restoreService().GuardLegacyRestoreReplay(ctx)
}

// ConfirmLegacyRestoreReplay confirms the receipt points to a legacy restore.
func (m *Module) ConfirmLegacyRestoreReplay(ctx context.Context, id int64) error {
	//nolint:wrapcheck // the rule's errors are the module's; a wrap would change their text
	return m.restoreService().ConfirmLegacyRestoreReplay(ctx, id)
}
