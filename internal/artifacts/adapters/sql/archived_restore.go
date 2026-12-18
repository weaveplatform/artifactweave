package sql

import (
	"context"

	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
)

var _ port.ArchivedRestoreReader = archivedItemStore{}

func (a archivedItemStore) RestoreItem(ctx context.Context, namespace, repository, fullPath string) (model.ArchivedItem, error) {
	parent, name, _, err := splitArchived(fullPath)
	if err != nil {
		return model.ArchivedItem{}, err
	}
	query := a.s.Dialect().Rebind(archivedSelect + " WHERE namespace = ? AND repo_key = ? AND path = ? AND name = ? ORDER BY id DESC LIMIT 1")
	record, err := scanArchived(a.s.Q(ctx).QueryRowContext(ctx, query, namespace, repository, parent, name))
	return record, a.s.Wrap("resolve archived restore file", err)
}

func (a archivedItemStore) RestoreVersion(
	ctx context.Context, k port.ArchivedVersionKey, executionID int64, limit int,
) ([]model.ArchivedItem, error) {
	if limit <= 0 {
		return nil, nil
	}
	return a.archived(ctx, archivedSelect+
		" WHERE namespace = ? AND repo_key = ? AND package_type = ? AND package_name = ? AND package_version = ?"+
		" AND execution_id = ? ORDER BY id LIMIT ?", k.Namespace, k.RepoKey, k.PackageType, k.PackageName, k.PackageVersion, executionID, limit)
}

func (a archivedItemStore) Manifest(ctx context.Context, namespace, name string) (model.ArchivedItem, error) {
	query := a.s.Dialect().Rebind(archivedSelect + " WHERE namespace = ? AND manifest_name = ?")
	record, err := scanArchived(a.s.Q(ctx).QueryRowContext(ctx, query, namespace, name))
	return record, a.s.Wrap("resolve archived manifest", err)
}
