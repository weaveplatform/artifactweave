package item

import (
	"context"
	"errors"
	"fmt"

	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

func (m archiveRestorer) checkRestoreVersion(ctx context.Context, cfg repo.Config, first model.ArchivedItem) error {
	if string(cfg.PackageType) != first.PackageType {
		return fmt.Errorf("restore destination must have package type %s: %w", first.PackageType, kernel.ErrInvalid)
	}
	index := m.store.Packages()
	p, err := index.Find(ctx, cfg.Key, first.PackageName)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return nil
	case err != nil:
		return fmt.Errorf("check restore destination package: %w", err)
	}
	_, err = index.Version(ctx, p.ID, first.PackageVersion)
	switch {
	case err == nil:
		return fmt.Errorf("restore destination package version already exists: %w: %w", ErrExists, kernel.ErrConflict)
	case errors.Is(err, kernel.ErrNotFound):
		return nil
	default:
		return fmt.Errorf("check restore destination package version: %w", err)
	}
}

func (m archiveRestorer) restoreVersionMembership(
	ctx context.Context, cfg repo.Config, first model.ArchivedItem, items []model.Item,
) error {
	index := m.store.Packages()
	at := first.Item.Created
	p, err := index.Ensure(ctx, model.Package{
		RepoKey: cfg.Key, Name: first.PackageName, Type: cfg.PackageType, Created: at,
	})
	if err != nil {
		return fmt.Errorf("restore package: %w", err)
	}
	v, err := index.Version(ctx, p.ID, first.PackageVersion)
	if errors.Is(err, kernel.ErrNotFound) {
		v, err = index.PutVersion(ctx, model.PackageVersion{
			PackageID: p.ID, Version: first.PackageVersion, Created: at,
			LastDownloaded: first.Stats.LastDownloaded,
		})
	}
	if err != nil {
		return fmt.Errorf("restore package version: %w", err)
	}
	for _, it := range items {
		if err := index.LinkFile(ctx, model.VersionFile{VersionID: v.ID, ItemID: it.ID}); err != nil {
			return fmt.Errorf("restore package file membership: %w", err)
		}
	}
	return nil
}
