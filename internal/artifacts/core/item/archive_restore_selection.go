package item

import (
	"context"
	"fmt"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

func (m archiveRestorer) selectRestoreRecords(
	ctx context.Context, sources []artapi.ArchiveRestorePath, whole bool, limit int,
) ([][]model.ArchivedItem, error) {
	reader, ok := m.store.ArchivedItems().(port.ArchivedRestoreReader)
	if !ok {
		return nil, fmt.Errorf("archived restore source lookup unavailable: %w", kernel.ErrStore)
	}
	units := make([][]model.ArchivedItem, 0, len(sources))
	seen := make(map[int64]struct{}, len(sources))
	versions := map[restoreVersionIdentity]struct{}{}
	for _, source := range sources {
		record, err := reader.RestoreItem(ctx, source.Namespace, source.Repository, source.Path)
		if err != nil {
			return nil, fmt.Errorf("select archived source %s/%s: %w", source.Repository, source.Path, err)
		}
		if record.Item.Folder {
			return nil, fmt.Errorf("restore from archived folders is unsupported: %w", kernel.ErrInvalid)
		}
		records := []model.ArchivedItem{record}
		if whole {
			identity, err := restoreIdentity(record)
			if err != nil {
				return nil, err
			}
			if _, exists := versions[identity]; exists {
				continue
			}
			versions[identity] = struct{}{}
			records, err = reader.RestoreVersion(ctx, identity.Key, identity.ExecutionID, limit-len(seen)+1)
			if err != nil {
				return nil, fmt.Errorf("expand archived restore package: %w", err)
			}
		}
		unique, err := boundedRestoreRecords(records, seen, limit)
		if err != nil {
			return nil, err
		}
		if len(unique) > 0 {
			units = append(units, unique)
		}
	}
	return units, nil
}

type restoreVersionIdentity struct {
	Key         port.ArchivedVersionKey
	ExecutionID int64
}

func restoreIdentity(record model.ArchivedItem) (restoreVersionIdentity, error) {
	if !sameRestoreVersion(nil, record) {
		return restoreVersionIdentity{}, fmt.Errorf("selected archive file has no package version: %w", kernel.ErrInvalid)
	}
	return restoreVersionIdentity{
		Key: port.ArchivedVersionKey{
			Namespace: record.Namespace, RepoKey: record.Item.RepoKey, PackageType: record.PackageType,
			PackageName: record.PackageName, PackageVersion: record.PackageVersion,
		},
		ExecutionID: record.ExecutionID,
	}, nil
}

func boundedRestoreRecords(
	records []model.ArchivedItem, seen map[int64]struct{}, limit int,
) ([]model.ArchivedItem, error) {
	if len(records) == 0 {
		return nil, fmt.Errorf("selected archive version has no files: %w", kernel.ErrNotFound)
	}
	unique := make([]model.ArchivedItem, 0, len(records))
	for _, record := range records {
		if record.Item.Folder {
			return nil, fmt.Errorf("restore from archived folders is unsupported: %w", kernel.ErrInvalid)
		}
		if _, exists := seen[record.ID]; exists {
			continue
		}
		if len(seen) == limit {
			return nil, fmt.Errorf("archive restore exceeds %d expanded files: %w", limit, kernel.ErrInvalid)
		}
		seen[record.ID] = struct{}{}
		unique = append(unique, record)
	}
	return unique, nil
}
