package item

import (
	"context"
	"fmt"
	"path"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

func (m archiveRestorer) PlanArchiveRestore(ctx context.Context, request artapi.ArchiveRestorePlan) ([]artapi.ArchiveRestoreUnit, error) {
	if m.cold == nil {
		return nil, artapi.ErrColdTierUnavailable
	}
	if !m.store.InTx(ctx) || request.Selection.MaxFiles <= 0 || len(request.Selection.Paths) == 0 {
		return nil, fmt.Errorf("archive restore plan requires a transaction and bounded selectors: %w", kernel.ErrInvalid)
	}
	selection := request.Selection
	groups, err := m.selectRestoreRecords(ctx, selection.Paths, selection.WholeVersion, selection.MaxFiles)
	if err != nil {
		return nil, err
	}
	units := make([]artapi.ArchiveRestoreUnit, 0, len(groups))
	reservations := restorePlanReservations{
		files: make(map[plannedRestorePath]bool), parents: make(map[plannedRestorePath]bool),
		versions: make(map[plannedRestoreVersion]bool),
	}
	for _, records := range groups {
		location := request.Target
		if request.Original {
			location = artapi.ArchiveRestoreLocation{Repository: records[0].Item.RepoKey, Rule: "original"}
		}
		target, err := m.bindRestoreLocation(ctx, location, records, selection.WholeVersion)
		if err != nil {
			return nil, err
		}
		if err := reservations.add(target, records, selection.WholeVersion); err != nil {
			return nil, err
		}
		unit := artapi.ArchiveRestoreUnit{
			WholeVersion: selection.WholeVersion, Destinations: []artapi.ArchiveRestoreDestination{target},
			Files: make([]artapi.ArchiveRestoreFile, 0, len(records)),
		}
		for _, record := range records {
			unit.Files = append(unit.Files, artapi.ArchiveRestoreFile{ID: record.ID, Size: record.Item.Size, SHA: record.ColdBlobSHA256})
		}
		units = append(units, unit)
	}
	return units, nil
}

func (m archiveRestorer) bindRestoreLocation(
	ctx context.Context, location artapi.ArchiveRestoreLocation, records []model.ArchivedItem, whole bool,
) (artapi.ArchiveRestoreDestination, error) {
	state, err := m.store.RemoteCache().Source(ctx, location.Repository)
	if err != nil {
		return artapi.ArchiveRestoreDestination{}, fmt.Errorf("read archive restore repository lifetime: %w", err)
	}
	cfg, err := m.store.Repos().Get(ctx, location.Repository)
	if err != nil {
		return artapi.ArchiveRestoreDestination{}, fmt.Errorf("read archive restore destination: %w", err)
	}
	project, err := m.restoreProjectIncarnation(ctx, cfg.ProjectKey)
	if err != nil {
		return artapi.ArchiveRestoreDestination{}, err
	}
	target := artapi.ArchiveRestoreDestination{
		Repository: cfg.Key, Incarnation: string(state.Repository), ProjectKey: cfg.ProjectKey,
		Prefix: location.Prefix, Rule: location.Rule, ProjectIncarnation: project,
	}
	if err := m.validateRestoreTarget(ctx, target.Prefix, cfg, records, whole); err != nil {
		return artapi.ArchiveRestoreDestination{}, err
	}
	return target, nil
}

type plannedRestorePath struct {
	repository, path string
}

type plannedRestoreVersion struct {
	repository, name, version string
}

type restorePlanReservations struct {
	files, parents map[plannedRestorePath]bool
	versions       map[plannedRestoreVersion]bool
}

func (r restorePlanReservations) add(target artapi.ArchiveRestoreDestination, records []model.ArchivedItem, whole bool) error {
	for _, record := range records {
		p := plannedRestorePath{target.Repository, path.Join(target.Prefix, record.Item.FullPath())}
		if r.files[p] || r.parents[p] {
			return fmt.Errorf("archive restore plan has colliding destinations: %w", kernel.ErrInvalid)
		}
		r.files[p] = true
		for name := path.Dir(p.path); name != kernel.RootPath; name = path.Dir(name) {
			parent := plannedRestorePath{target.Repository, name}
			if r.parents[parent] {
				break
			}
			if r.files[parent] {
				return fmt.Errorf("archive restore plan uses an output file as a destination folder: %w", kernel.ErrInvalid)
			}
			r.parents[parent] = true
		}
	}
	if whole {
		v := plannedRestoreVersion{target.Repository, records[0].PackageName, records[0].PackageVersion}
		if r.versions[v] {
			return fmt.Errorf("archive restore plan has colliding package versions: %w", kernel.ErrInvalid)
		}
		r.versions[v] = true
	}
	return nil
}
