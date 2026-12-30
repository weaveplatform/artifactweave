package item

import (
	"context"
	"errors"
	"fmt"
	"path"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

func (m archiveRestorer) PlanArchiveRestore(ctx context.Context, request artapi.ArchiveRestorePlan) ([]artapi.ArchiveRestoreUnit, error) {
	if m.cold == nil {
		return nil, artapi.ErrColdTierUnavailable
	}
	selection := request.Selection
	if !m.store.InTx(ctx) || selection.MaxFiles <= 0 || (len(selection.Paths) == 0) == (len(selection.Manifests) == 0) ||
		len(selection.Manifests) != 0 && !selection.WholeVersion {
		return nil, fmt.Errorf("archive restore plan requires a transaction and bounded selectors: %w", kernel.ErrInvalid)
	}
	var groups [][]model.ArchivedItem
	var err error
	if len(selection.Manifests) != 0 {
		groups, err = m.selectManifestRecords(ctx, selection)
	} else {
		groups, err = m.selectRestoreRecords(ctx, selection.Paths, selection.WholeVersion, selection.MaxFiles)
	}
	if err != nil {
		return nil, err
	}
	// A plan names the files a restore was asked for, and both selections
	// leave evidence records out. A file's evidence is found when its unit
	// runs (restoreCompanions) and is in no unit's files, limit or
	// reservations.
	units := make([]artapi.ArchiveRestoreUnit, 0, len(groups))
	reservations := restorePlanReservations{
		files: make(map[plannedRestorePath]bool), parents: make(map[plannedRestorePath]bool),
		versions: make(map[plannedRestoreVersion]bool),
	}
	for _, records := range groups {
		targets, selected, err := m.planRestoreDestinations(ctx, request, records)
		if err != nil {
			return nil, err
		}
		if err := reservations.add(targets[selected], records, selection.WholeVersion); err != nil {
			return nil, err
		}
		unit := artapi.ArchiveRestoreUnit{
			WholeVersion: selection.WholeVersion, Destinations: targets,
			Files: make([]artapi.ArchiveRestoreFile, 0, len(records)),
		}
		for _, record := range records {
			unit.Files = append(unit.Files, artapi.ArchiveRestoreFile{
				ID: record.ID, Size: record.Item.Size, SHA: record.ColdBlobSHA256,
				Path: record.Item.RepoKey + "/" + record.Item.FullPath(),
			})
		}
		units = append(units, unit)
	}
	return units, nil
}

func (m archiveRestorer) planRestoreDestinations(
	ctx context.Context, plan artapi.ArchiveRestorePlan, records []model.ArchivedItem,
) ([]artapi.ArchiveRestoreDestination, int, error) {
	location := plan.Target
	if plan.Original {
		location = artapi.ArchiveRestoreLocation{Repository: records[0].Item.RepoKey, Rule: "original"}
	}
	primary, cfg, primaryErr := m.bindRestoreLocation(ctx, location)
	if primaryErr == nil {
		primaryErr = m.validateRestoreTarget(ctx, primary.Prefix, cfg, records, plan.Selection.WholeVersion)
	}
	if !plan.Original || plan.Fallback.Repository == "" || primaryErr != nil && !canFallbackRestore(primaryErr) {
		if primaryErr != nil {
			return nil, 0, primaryErr
		}
		return []artapi.ArchiveRestoreDestination{primary}, 0, nil
	}
	fallback, cfg, err := m.bindRestoreLocation(ctx, plan.Fallback)
	if primaryErr == nil {
		// Pin the alternate lifetime now, and check its eligibility only
		// if the original becomes unavailable when the work runs.
		if errors.Is(err, errRestoreRepositoryMissing) {
			return []artapi.ArchiveRestoreDestination{primary}, 0, nil
		}
		if err != nil {
			return nil, 0, err
		}
		return []artapi.ArchiveRestoreDestination{primary, fallback}, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	if err := m.validateRestoreTarget(ctx, fallback.Prefix, cfg, records, plan.Selection.WholeVersion); err != nil {
		return nil, 0, err
	}
	if primary.Repository != "" {
		return []artapi.ArchiveRestoreDestination{primary, fallback}, 1, nil
	}
	return []artapi.ArchiveRestoreDestination{fallback}, 0, nil
}

func (m archiveRestorer) bindRestoreLocation(
	ctx context.Context, location artapi.ArchiveRestoreLocation,
) (artapi.ArchiveRestoreDestination, repo.Config, error) {
	state, cfg, err := m.restoreRepository(ctx, location.Repository)
	if err != nil {
		return artapi.ArchiveRestoreDestination{}, repo.Config{}, err
	}
	project, err := m.restoreProjectIncarnation(ctx, cfg.ProjectKey)
	if err != nil {
		return artapi.ArchiveRestoreDestination{}, repo.Config{}, err
	}
	return artapi.ArchiveRestoreDestination{
		Repository: cfg.Key, Incarnation: string(state.Repository), ProjectKey: cfg.ProjectKey,
		Prefix: location.Prefix, Rule: location.Rule, ProjectIncarnation: project,
	}, cfg, nil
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
