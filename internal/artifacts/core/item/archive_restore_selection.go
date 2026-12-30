package item

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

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
		if err == nil && isArchivedEvidence(record) {
			// Evidence returns with the file it is about and is named by
			// no selection: asked for by path it is as absent as a path
			// nothing was archived at.
			err = kernel.ErrNotFound
		}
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
	// A version's records hold no evidence, which has no package version;
	// this keeps it so whatever a store returns.
	records = slices.DeleteFunc(slices.Clone(records), isArchivedEvidence)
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
			return nil, fmt.Errorf("archive restore exceeds %d expanded files: %w: %w", limit, artapi.ErrArchiveRestoreLimit, kernel.ErrInvalid)
		}
		seen[record.ID] = struct{}{}
		unique = append(unique, record)
	}
	return unique, nil
}

// selectManifestRecords resolves each Smart Archiving manifest name to the
// whole archived version that carries it. A name that is unknown, expired, or
// archived outside the caller's scope gets one answer, so a reference never
// discloses another project's archive. Each entry may be the bare name or a
// path ending in /<name> [I]: the search returns only a name, and the field
// is called a path.
func (m archiveRestorer) selectManifestRecords(ctx context.Context, selection artapi.ArchiveRestoreSelection) ([][]model.ArchivedItem, error) {
	reader, ok := m.store.ArchivedItems().(port.ArchivedRestoreReader)
	if !ok {
		return nil, fmt.Errorf("archived manifest lookup unavailable: %w", kernel.ErrStore)
	}
	units := make([][]model.ArchivedItem, 0, len(selection.Manifests))
	seen := make(map[int64]struct{})
	names := make(map[string]struct{}, len(selection.Manifests))
	now := m.items.now()
	for _, reference := range selection.Manifests {
		name := reference[strings.LastIndexByte(reference, '/')+1:]
		if _, repeated := names[name]; repeated || name == "" {
			return nil, fmt.Errorf("manifestPaths names %q twice or not at all: %w", reference, kernel.ErrInvalid)
		}
		names[name] = struct{}{}
		record, err := reader.Manifest(ctx, selection.Namespace, name)
		if errors.Is(err, kernel.ErrNotFound) ||
			err == nil && (record.Expired(now) || !inArchivedScope(record, selection.Scope) || isArchivedEvidence(record)) {
			return nil, fmt.Errorf("no archived package has the manifest %q: %w", reference, kernel.ErrInvalid)
		}
		if err != nil {
			return nil, fmt.Errorf("resolve archived manifest %q: %w", reference, err)
		}
		identity, err := restoreIdentity(record)
		if err != nil {
			return nil, err
		}
		records, err := reader.RestoreVersion(ctx, identity.Key, identity.ExecutionID, selection.MaxFiles-len(seen)+1)
		if err != nil {
			return nil, fmt.Errorf("expand archived restore package: %w", err)
		}
		unique, err := boundedRestoreRecords(records, seen, selection.MaxFiles)
		if err != nil {
			return nil, err
		}
		units = append(units, unique)
	}
	return units, nil
}

// inArchivedScope applies the search's scope to a restore reference: an exact
// project lifetime, or global and unclassified legacy copies for the empty scope.
func inArchivedScope(record model.ArchivedItem, scope artapi.ArchivedScope) bool {
	if record.Project == nil {
		return scope.ProjectKey == ""
	}
	return record.Project.Key == scope.ProjectKey && record.Project.Incarnation == scope.Incarnation
}
