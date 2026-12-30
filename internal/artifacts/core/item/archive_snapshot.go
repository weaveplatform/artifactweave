package item

import (
	"context"
	"errors"
	"fmt"
	"slices"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

type archiveSnapshot struct {
	repository model.RepositoryIncarnation
	files      []model.Item
	// evidence is the evidence of files, which is staged, recorded and
	// removed with them and is in none of the unit's counts or checks of
	// its version (P23 LIFE-01a).
	evidence []model.Item
	version  artapi.IndexVersion
}

func versionKey(req artapi.ArchiveRequest) port.ArchivedVersionKey {
	return port.ArchivedVersionKey{
		Namespace: req.Namespace, RepoKey: req.Repository,
		PackageType: string(req.Version.Package.Repository.PackageType), PackageName: req.Version.Package.Name, PackageVersion: req.Version.Version,
	}
}

func (m archiveMover) alreadyArchived(ctx context.Context, req artapi.ArchiveRequest) (bool, error) {
	archived := m.store.ArchivedItems()
	if req.Version != nil {
		exists, err := archived.HasVersion(ctx, versionKey(req))
		if err != nil {
			return false, fmt.Errorf("look up archived version: %w", err)
		}
		return exists, nil
	}
	items, err := archived.FindItems(ctx, req.Repository, req.Item.Path)
	if err != nil {
		return false, fmt.Errorf("look up archived item: %w", err)
	}
	return slices.ContainsFunc(items, func(a model.ArchivedItem) bool {
		return a.Namespace == req.Namespace && sameSelectedItem(a.Item, *req.Item)
	}), nil
}

func sameSelectedItem(it model.Item, expected artapi.ArchiveItemRef) bool {
	return it.ID == expected.ID && it.FullPath() == expected.Path && it.Actual.SHA256 == expected.SHA256 &&
		it.Updated.Equal(expected.Updated)
}

// archiveRepository takes the repository lifetime lock before item or index
// locks. It serializes duplicate detection with another archive publication
// in the same repository and fences delete/recreate while moving a unit.
func (m archiveMover) archiveRepository(ctx context.Context, key string) (repo.Config, model.RepositoryIncarnation, error) {
	source, err := m.store.RemoteCache().Source(ctx, key)
	if err != nil {
		return repo.Config{}, "", fmt.Errorf("lock archive repository: %w", err)
	}
	cfg, err := m.store.Repos().Get(ctx, key)
	if err != nil {
		return repo.Config{}, "", fmt.Errorf("read archive repository: %w", err)
	}
	if cfg.Class != repo.Local && cfg.Class != repo.Federated {
		return repo.Config{}, "", fmt.Errorf("archive repository %s must be local or federated: %w", key, kernel.ErrInvalid)
	}
	if cfg.PackageType == repo.ReleaseBundles {
		return repo.Config{}, "", fmt.Errorf("release bundle content has its own lifecycle: %w", kernel.ErrForbidden)
	}
	return cfg, source.Repository, nil
}

// loadArchiveUnit reads and locks the unit's files, then lists their
// evidence.
func (m archiveMover) loadArchiveUnit(ctx context.Context, req artapi.ArchiveRequest) (archiveSnapshot, error) {
	snap, err := m.loadArchiveFiles(ctx, req)
	if err != nil {
		return snap, err
	}
	snap.evidence, err = m.archiveCompanions(ctx, req.Repository, snap.files)
	return snap, err
}

func (m archiveMover) loadArchiveFiles(ctx context.Context, req artapi.ArchiveRequest) (archiveSnapshot, error) {
	var snap archiveSnapshot
	if req.Item != nil {
		it, err := m.archiveItem(ctx, req.Repository, req.Item.ID)
		if err != nil {
			return snap, err
		}
		if !sameSelectedItem(it, *req.Item) {
			return snap, fmt.Errorf("archive item replaced since selection: %w", kernel.ErrConflict)
		}
		snap.files = []model.Item{it}
		return snap, nil
	}
	index := m.store.Packages()
	versions, ok := index.(port.PackageIndexPages)
	if !ok {
		return snap, fmt.Errorf("guard indexed archive version: %w", kernel.ErrStore)
	}

	// Lock items in the stored order, then guard the version. Item writes
	// take their item lock before they advance linked versions' revisions.
	files, err := index.Files(ctx, req.Version.ID)
	if err != nil {
		return snap, fmt.Errorf("read archive version files: %w", err)
	}
	snap.files = make([]model.Item, 0, len(files))
	for _, id := range files {
		it, err := m.archiveItem(ctx, req.Repository, id)
		if err != nil {
			return snap, err
		}
		snap.files = append(snap.files, it)
	}
	current, err := versions.IndexVersion(ctx, *req.Version, 0)
	if err != nil {
		return snap, fmt.Errorf("guard archive version: %w", err)
	}
	members, err := index.Files(ctx, current.ID)
	if err != nil {
		return snap, fmt.Errorf("recheck archive version files: %w", err)
	}
	if current.MutationRevision != req.Version.MutationRevision || !slices.Equal(files, members) {
		return snap, fmt.Errorf("archive version changed since selection: %w", kernel.ErrConflict)
	}
	if len(files) == 0 {
		return snap, fmt.Errorf("archive version has no files: %w", kernel.ErrNotFound)
	}
	snap.version = current
	return snap, nil
}

func (m archiveMover) archiveItem(ctx context.Context, repository string, id int64) (model.Item, error) {
	it, err := m.store.Items().GetByID(ctx, id)
	if err != nil {
		return it, fmt.Errorf("lock archive item %d: %w", id, err)
	}
	if it.RepoKey != repository || it.Folder || it.Cached {
		return it, fmt.Errorf("archive item %d is not a file in %s: %w", id, repository, kernel.ErrConflict)
	}
	// No selection names one (every items search leaves the evidence
	// folder out), and archived alone it would leave the file it is about
	// hot without it.
	if artapi.IsEvidencePath(it.FullPath()) {
		return it, fmt.Errorf("archive item %d is evidence, which is archived with the file it is about: %w", id, kernel.ErrInvalid)
	}
	return it, nil
}

func sameArchiveFiles(before, after []model.Item) bool {
	return slices.EqualFunc(before, after, func(a, b model.Item) bool {
		return a.ID == b.ID && a.FullPath() == b.FullPath() && a.Actual == b.Actual && a.Original == b.Original &&
			a.Size == b.Size && a.MimeType == b.MimeType && a.CreatedBy == b.CreatedBy && a.ModifiedBy == b.ModifiedBy &&
			a.Created.Equal(b.Created) && a.Modified.Equal(b.Modified) && a.Updated.Equal(b.Updated)
	})
}

func changedArchiveUnit(err error) error {
	if errors.Is(err, kernel.ErrNotFound) {
		return fmt.Errorf("archive unit disappeared during staging: %w: %w", kernel.ErrConflict, err)
	}
	return err
}
