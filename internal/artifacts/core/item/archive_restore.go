package item

import (
	"context"
	"fmt"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
)

type archiveRestorer struct {
	store    archiveStore
	items    *Service
	cold     blob.Store
	projects accessapi.Projects
}

// NewArchiveRestorer binds the same metadata transactions and hot item
// service used by normal artifact publication to the configured cold tier.
func NewArchiveRestorer(store archiveStore, items *Service, cold blob.Store, projects accessapi.Projects) artapi.ArchiveRestore {
	return archiveRestorer{store: store, items: items, cold: cold, projects: projects}
}

func (m archiveRestorer) RestoreArchiveUnit(ctx context.Context, unit artapi.ArchiveRestoreUnit, checks artapi.ArchiveRestoreChecks) error {
	if m.cold == nil {
		return artapi.ErrColdTierUnavailable
	}
	if m.store.InTx(ctx) || m.items.Blobs == nil {
		return fmt.Errorf("archive restore requires a hot store and its own metadata transactions: %w", kernel.ErrStore)
	}
	if checks.Authorize == nil || checks.Record == nil || len(unit.Files) == 0 || len(unit.Destinations) == 0 {
		return fmt.Errorf("archive restore requires a unit and execution checks: %w", kernel.ErrInvalid)
	}
	snap, err := m.snapshotRestore(ctx, unit, checks.Authorize)
	if err != nil {
		return err
	}
	files, err := m.stageRestoreUnit(ctx, snap.target, snap.config, snap.records, snap.actor)
	if err != nil {
		return err
	}
	return m.commitRestore(ctx, snap, unit, files, checks)
}
