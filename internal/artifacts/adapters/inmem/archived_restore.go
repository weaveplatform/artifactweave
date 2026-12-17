package inmem

import (
	"cmp"
	"context"

	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
)

var _ port.ArchivedRestoreReader = archivedItemStore{}

func (a archivedItemStore) RestoreItem(ctx context.Context, namespace, repository, fullPath string) (model.ArchivedItem, error) {
	var record model.ArchivedItem
	parent, name, err := archivedLocation(model.Item{Name: fullPath})
	if err != nil {
		return record, err
	}
	canonical := name
	if parent != kernel.RootPath {
		canonical = parent + "/" + name
	}
	err = a.s.Do(ctx, func() error {
		for id, v := range a.items().Rows {
			if id > record.ID && v.Namespace == namespace && v.Item.RepoKey == repository && v.Item.FullPath() == canonical {
				record, _ = a.items().Get(id)
			}
		}
		if record.ID == 0 {
			return memtx.NotFound("archived restore file", fullPath)
		}
		return nil
	})
	return record, err
}

func (a archivedItemStore) RestoreVersion(
	ctx context.Context, k port.ArchivedVersionKey, executionID int64, limit int,
) ([]model.ArchivedItem, error) {
	if limit <= 0 {
		return nil, nil
	}
	var records []model.ArchivedItem
	err := a.s.Do(ctx, func() error {
		records = a.items().All(func(_ int64, v model.ArchivedItem) bool {
			return v.Namespace == k.Namespace && v.Item.RepoKey == k.RepoKey &&
				v.PackageType == k.PackageType && v.PackageName == k.PackageName && v.PackageVersion == k.PackageVersion &&
				v.ExecutionID == executionID
		}, func(x, y model.ArchivedItem) int { return cmp.Compare(x.ID, y.ID) })
		records = records[:min(len(records), limit)]
		return nil
	})
	return records, err
}

func (a archivedItemStore) Manifest(ctx context.Context, namespace, name string) (model.ArchivedItem, error) {
	var record model.ArchivedItem
	err := a.s.Do(ctx, func() error {
		for id, v := range a.items().Rows {
			if name != "" && v.Namespace == namespace && v.ManifestName == name {
				record, _ = a.items().Get(id)
				return nil
			}
		}
		return memtx.NotFound("archived manifest", name)
	})
	return record, err
}
