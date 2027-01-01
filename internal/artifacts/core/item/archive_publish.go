package item

import (
	"context"
	"fmt"
	"time"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artifactevents "github.com/weaveplatform/artifactweave/internal/artifacts/core/events"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/pkgindex"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

func (m archiveMover) publishArchive(
	ctx context.Context, req artapi.ArchiveRequest, cfg repo.Config, snap archiveSnapshot,
	staged map[string]stagedArchiveBlob, skipTrashcan bool,
) (artapi.ArchiveResult, error) {
	trash := false
	if !skipTrashcan {
		var err error
		if trash, err = TrashEnabled(ctx, m.store); err != nil {
			return artapi.ArchiveResult{}, err
		}
	}
	at := m.items.now()
	project, err := m.archiveProject(ctx, cfg.Key)
	if err != nil {
		return artapi.ArchiveResult{}, err
	}
	records, err := m.archiveRecords(ctx, req, snap.files, at)
	if err != nil {
		return artapi.ArchiveResult{}, err
	}
	for i := range records {
		records[i].Project = &project
	}
	var companions []model.ArchivedItem
	if len(records) != 0 {
		// After the project is set, and after a version's records took
		// their manifest's time: a companion copies both.
		if companions, err = m.companionRecords(ctx, snap.evidence, records[0]); err != nil {
			return artapi.ArchiveResult{}, err
		}
	}
	result, err := m.persistArchiveRecords(ctx, records, companions, staged)
	if err != nil {
		return artapi.ArchiveResult{}, err
	}
	ctx = artifactevents.WithActor(ctx, req.Actor)
	if err := m.removeArchivedFiles(ctx, cfg, snap, records, req.Actor, at, trash); err != nil {
		return artapi.ArchiveResult{}, err
	}
	if err := m.removeArchivedEvidence(ctx, cfg, companions, req.Actor, at, trash); err != nil {
		return artapi.ArchiveResult{}, err
	}
	return result, nil
}

func (m archiveMover) archiveProject(ctx context.Context, key string) (model.ArchivedProject, error) {
	repository, err := m.store.Repos().ProjectRepository(ctx, key)
	if err != nil {
		return model.ArchivedProject{}, fmt.Errorf("read archive repository ownership: %w", err)
	}
	project := model.ArchivedProject{Key: repository.ProjectKey}
	if project.Key == "" {
		return project, nil
	}
	if m.items.ProjectIncarnation == nil {
		return model.ArchivedProject{}, fmt.Errorf("archive project lifetime reader is unavailable: %w", kernel.ErrStore)
	}
	project.Incarnation, err = m.items.ProjectIncarnation(ctx, project.Key)
	if err != nil {
		return model.ArchivedProject{}, fmt.Errorf("read archive project lifetime: %w", err)
	}
	return project, nil
}

func (m archiveMover) removeArchivedFiles(
	ctx context.Context, cfg repo.Config, snap archiveSnapshot, records []model.ArchivedItem, by string, at time.Time, trash bool,
) error {
	hooks, env := m.items.format(cfg.PackageType), m.items.env()
	// Archive hooks can read metadata and request derived work. They cannot
	// read or write blob content, recursively remove files, or move them.
	env.Blobs, env.Derive, env.Underive, env.Remove, env.Move = nil, nil, nil, nil, nil
	env.ReindexArchive = func(ctx context.Context) error {
		return m.items.enqueueArchiveReindex(ctx, cfg, snap.repository)
	}
	before, _ := hooks.(format.ArchiveDeleting)
	var versions []model.PackageVersion
	// Archiving takes the file from its path, which a promotion that holds
	// it refuses as it refuses a delete: the whole unit stays hot.
	for _, record := range records {
		refusal, err := m.items.protectedFile(ctx, cfg.Key, false, record.Item.FullPath())
		if err != nil {
			return err
		}
		if refusal != nil {
			return refused(refusal)
		}
	}
	for _, record := range records {
		it := record.Item
		if before != nil {
			if err := before.ArchiveDeleting(ctx, env, cfg, it); err != nil {
				return fmt.Errorf("prepare archive removal of %s: %w", it.FullPath(), err)
			}
		}
		linked, err := m.store.Packages().VersionsOf(ctx, it.ID)
		if err != nil {
			return fmt.Errorf("read archive file's package links: %w", err)
		}
		versions = append(versions, linked...)
		if err := m.removeArchivedFile(ctx, cfg, record, by, at, trash); err != nil {
			return err
		}
	}
	if err := m.settleArchiveVersions(ctx, cfg.PackageType, versions); err != nil {
		return fmt.Errorf("prune archived package memberships: %w", err)
	}
	if after, ok := hooks.(format.ArchiveDeleted); ok {
		if err := after.ArchiveDeleted(ctx, env, cfg, snap.files, snap.version.ID != 0); err != nil {
			return fmt.Errorf("refresh metadata after archive removal: %w", err)
		}
	}
	return nil
}

func (m archiveMover) removeArchivedFile(
	ctx context.Context, cfg repo.Config, record model.ArchivedItem, by string, at time.Time, trash bool,
) error {
	it := record.Item
	if trash {
		// A trash entry takes over the item's existing hot reference.
		if _, err := m.store.Trash().Add(ctx, model.TrashEntry{
			Record:    model.TrashRecord{Item: it, Properties: record.Properties, PackageType: string(cfg.PackageType)},
			DeletedAt: at, DeletedBy: by,
		}); err != nil {
			return fmt.Errorf("archive item %s into trash: %w", it.FullPath(), err)
		}
	}
	removed, err := m.store.Items().Delete(ctx, cfg.Key, false, it.FullPath())
	if err != nil {
		return fmt.Errorf("remove archived item %s: %w", it.FullPath(), err)
	}
	if len(removed.Removed) != 1 || removed.Removed[0].ID != it.ID || removed.Removed[0].Folder {
		return fmt.Errorf("archive removal exceeded the verified file %s: %w", it.FullPath(), kernel.ErrConflict)
	}
	if !trash {
		if _, err := m.store.Blobs().Unref(ctx, it.Actual.SHA256, 1); err != nil {
			return fmt.Errorf("release hot reference for %s: %w", it.FullPath(), err)
		}
	}
	// Keep local deletion events. The separate item feed would publish a
	// federation tombstone and remove the peer's still-hot copy.
	return m.items.emitArtifact(ctx, artapi.ArtifactDeleted, it, nil, by, at)
}

// settleArchiveVersions updates the index from surviving membership. Nix
// needs both its narinfo and referenced archive, and a published model needs
// its manifest and every declared file. Losing a required item withdraws
// each affected version even when other linked items remain hot.
func (m archiveMover) settleArchiveVersions(ctx context.Context, kind repo.PackageType, versions []model.PackageVersion) error {
	seen := make(map[int64]bool, len(versions))
	for _, v := range versions {
		if seen[v.ID] {
			continue
		}
		seen[v.ID] = true
		ids, err := m.store.Packages().Files(ctx, v.ID)
		if err != nil {
			return fmt.Errorf("read surviving archive package files: %w", err)
		}
		if len(ids) == 0 || kind == repo.Nix || kind == repo.MachineLearning {
			if err := pkgindex.DropVersion(ctx, m.store, v); err != nil {
				return fmt.Errorf("withdraw archived package version: %w", err)
			}
			continue
		}
		switch kind {
		case repo.Alpine, repo.Conda, repo.Cran, repo.Debian, repo.Opkg, repo.RPM, repo.LuaRocks:
			if err := m.refreshArchiveVersionDate(ctx, v, ids); err != nil {
				return err
			}
		}
	}
	return nil
}

// These formats date a version by the earliest linked package file. The
// index has already classified the files, so refreshing the date needs only
// the surviving item rows.
func (m archiveMover) refreshArchiveVersionDate(ctx context.Context, v model.PackageVersion, ids []int64) error {
	var earliest time.Time
	for _, id := range ids {
		it, err := m.store.Items().GetByID(ctx, id)
		if err != nil {
			return fmt.Errorf("read surviving archive package item: %w", err)
		}
		if earliest.IsZero() || it.Created.Before(earliest) {
			earliest = it.Created
		}
	}
	if !earliest.Equal(v.Created) {
		v.Created = earliest
		if _, err := m.store.Packages().PutVersion(ctx, v); err != nil {
			return fmt.Errorf("refresh archive package version date: %w", err)
		}
	}
	return nil
}
