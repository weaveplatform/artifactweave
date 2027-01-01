package item

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path"
	"reflect"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

type restoreSnapshot struct {
	target  artapi.ArchiveRestoreDestination
	config  repo.Config
	actor   string
	records []model.ArchivedItem
	// evidence is the archived evidence of records, which returns with
	// them (P23 LIFE-01a). It is asked no right, gate or format and is in
	// none of the unit's counts.
	evidence []restoreCompanion
	// caller is the authorised restoring user, whom the unit's
	// BEFORE_CREATE workers see (HOOK-03).
	caller func(context.Context) context.Context
}

func (m archiveRestorer) snapshotRestore(
	ctx context.Context, unit artapi.ArchiveRestoreUnit, authorize func(context.Context) (context.Context, error),
) (restoreSnapshot, error) {
	var snap restoreSnapshot
	err := m.store.Tx(ctx, func(ctx context.Context) error {
		current, err := authorize(ctx)
		if err != nil {
			return fmt.Errorf("authorize archive source read: %w", err)
		}
		principal, err := kernel.RequireAuthenticated(current)
		if err != nil {
			return fmt.Errorf("archive restore caller: %w", err)
		}
		snap.actor = principal.Name
		if d, ok := accessapi.DeciderFrom(current); ok {
			snap.caller = func(ctx context.Context) context.Context { return accessapi.WithCaller(ctx, principal, d) }
		}
		snap.records, err = m.restoreSourceFiles(current, unit)
		if err != nil {
			return err
		}
		for i, target := range unit.Destinations {
			snap.target = target
			snap.config, err = m.checkRestoreTarget(current, target, snap.records, unit.WholeVersion)
			if err == nil || i != 0 || target.Rule != "original" || !canFallbackRestore(err) {
				break
			}
		}
		if err != nil {
			return err
		}
		snap.evidence, err = m.restoreCompanions(current, snap.records, snap.target.Prefix)
		return err
	})
	if err != nil {
		return restoreSnapshot{}, fmt.Errorf("prepare archive restore unit: %w", err)
	}
	return snap, nil
}

func (m archiveRestorer) commitRestore(
	ctx context.Context, snap restoreSnapshot, unit artapi.ArchiveRestoreUnit,
	files []stagedRestoreFile, evidence []restoreCompanion, checks artapi.ArchiveRestoreChecks,
) error {
	err := m.store.Tx(ctx, func(ctx context.Context) error {
		current, err := checks.Authorize(ctx)
		if err != nil {
			return fmt.Errorf("authorize archive restore publication: %w", err)
		}
		records, err := m.restoreSourceFiles(current, unit)
		if err != nil {
			return err
		}
		cfg, err := m.checkRestoreTarget(current, snap.target, records, unit.WholeVersion)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(cfg, snap.config) {
			return fmt.Errorf("archive restore destination changed during verification: %w", kernel.ErrConflict)
		}
		// Evidence archived with the unit is immutable until it expires,
		// so what differs here is a record an expiry sweep took since the
		// unit was staged: the unit is tried again without it.
		found, err := m.restoreCompanions(current, records, snap.target.Prefix)
		if err != nil {
			return err
		}
		if !sameRestoreCompanions(evidence, found) {
			return fmt.Errorf("archived evidence changed during verification: %w", kernel.ErrConflict)
		}
		inserted, err := m.restoreRecords(current, cfg, files, evidence, snap.actor)
		if err != nil {
			return err
		}
		if unit.WholeVersion {
			if err := m.restoreVersionMembership(current, cfg, records[0], inserted); err != nil {
				return err
			}
		}
		return checks.Record(current, snap.target)
	})
	if err != nil {
		return fmt.Errorf("publish archive restore unit: %w", err)
	}
	return nil
}

func (m archiveRestorer) restoreSourceFiles(ctx context.Context, unit artapi.ArchiveRestoreUnit) ([]model.ArchivedItem, error) {
	records := make([]model.ArchivedItem, 0, len(unit.Files))
	for _, ref := range unit.Files {
		record, err := m.store.ArchivedItems().Item(ctx, ref.ID)
		if err != nil {
			return nil, fmt.Errorf("read archive restore source %d: %w", ref.ID, err)
		}
		if record.Item.Folder || record.Item.Size != ref.Size || record.ColdBlobSHA256 != ref.SHA || record.Item.Actual.SHA256 != ref.SHA {
			return nil, fmt.Errorf("archive source %d changed: %w", ref.ID, kernel.ErrConflict)
		}
		if unit.WholeVersion && !sameRestoreVersion(records, record) {
			return nil, fmt.Errorf("archive source %d is outside the selected package version: %w", ref.ID, kernel.ErrConflict)
		}
		records = append(records, record)
	}
	return records, nil
}

func sameRestoreVersion(before []model.ArchivedItem, record model.ArchivedItem) bool {
	if record.PackageType == "" || record.PackageName == "" || record.PackageVersion == "" {
		return false
	}
	if len(before) == 0 {
		return true
	}
	first := before[0]
	return first.Namespace == record.Namespace && first.Item.RepoKey == record.Item.RepoKey &&
		first.PackageType == record.PackageType && first.PackageName == record.PackageName &&
		first.PackageVersion == record.PackageVersion && first.ExecutionID == record.ExecutionID
}

func (m archiveRestorer) checkRestoreTarget(
	ctx context.Context, target artapi.ArchiveRestoreDestination, records []model.ArchivedItem, whole bool,
) (repo.Config, error) {
	state, cfg, err := m.restoreRepository(ctx, target.Repository)
	if err != nil {
		return repo.Config{}, err
	}
	if string(state.Repository) != target.Incarnation || cfg.ProjectKey != target.ProjectKey {
		return repo.Config{}, fmt.Errorf("archive restore destination changed owners or lifetime: %w", kernel.ErrConflict)
	}
	project, err := m.restoreProjectIncarnation(ctx, cfg.ProjectKey)
	if err != nil {
		return repo.Config{}, err
	}
	if project != target.ProjectIncarnation {
		return repo.Config{}, fmt.Errorf("archive restore destination project was replaced: %w", kernel.ErrConflict)
	}
	if err := m.validateRestoreTarget(ctx, target.Prefix, cfg, records, whole); err != nil {
		return repo.Config{}, err
	}
	return cfg, nil
}

var errRestoreRepositoryMissing = errors.New("archive restore repository missing")

func canFallbackRestore(err error) bool {
	return errors.Is(err, errRestoreRepositoryMissing) || errors.Is(err, ErrExists)
}

func (m archiveRestorer) restoreRepository(ctx context.Context, key string) (model.SourceIdentity, repo.Config, error) {
	state, err := m.store.RemoteCache().Source(ctx, key)
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		return model.SourceIdentity{}, repo.Config{}, fmt.Errorf("lock archive restore destination: %w", err)
	}
	cfg, cfgErr := m.store.Repos().Get(ctx, key)
	if errors.Is(cfgErr, kernel.ErrNotFound) {
		return model.SourceIdentity{}, repo.Config{}, fmt.Errorf("archive restore destination %s: %w: %w", key, errRestoreRepositoryMissing, cfgErr)
	}
	if cfgErr != nil {
		return model.SourceIdentity{}, repo.Config{}, fmt.Errorf("read archive restore destination: %w", cfgErr)
	}
	if err != nil {
		return model.SourceIdentity{}, repo.Config{}, fmt.Errorf("archive restore destination %s has no lifetime: %w", key, kernel.ErrStore)
	}
	return state, cfg, nil
}

func (m archiveRestorer) restoreProjectIncarnation(ctx context.Context, key string) (string, error) {
	if key == "" {
		return "", nil
	}
	if m.projects == nil {
		return "", fmt.Errorf("archive restore project ownership lookup unavailable: %w", kernel.ErrStore)
	}
	id, err := m.projects.Incarnation(ctx, key)
	if err != nil {
		return "", fmt.Errorf("read archive restore project lifetime: %w", err)
	}
	return id, nil
}

func (m archiveRestorer) validateRestoreTarget(
	ctx context.Context, prefix string, cfg repo.Config, records []model.ArchivedItem, whole bool,
) error {
	if cfg.Class != repo.Local && cfg.Class != repo.Federated || cfg.PackageType == repo.ReleaseBundles {
		return fmt.Errorf("archive restore destination must be a writable repository: %w", kernel.ErrInvalid)
	}
	if err := m.items.EdgeGate(ctx, cfg, false); err != nil {
		return refusedRestore(EdgeRefusal(cfg).Message, err)
	}
	for _, record := range records {
		if err := m.items.EvidenceGate(ctx, cfg, false, path.Join(prefix, record.Item.FullPath())); err != nil {
			return refusedRestore(EvidenceRefusal(cfg).Message, err)
		}
	}
	if err := m.checkRestorePaths(ctx, prefix, cfg, records); err != nil {
		return err
	}
	if whole {
		if err := m.checkRestoreVersion(ctx, cfg, records[0]); err != nil {
			return err
		}
	}
	return nil
}

// refusedRestore is err, the refusal of a destination, as a 403 that says
// message. The restore routes answer the first API error of the chain, and
// kernel.ErrForbidden is one whose text is "Forbidden": the refusal's own
// text goes ahead of it, or a client would be told nothing of the cause.
func refusedRestore(message string, err error) error {
	return fmt.Errorf("%w (%w): %w", apierror.New(http.StatusForbidden, message), kernel.ErrForbidden, err)
}

func (m archiveRestorer) checkRestorePaths(
	ctx context.Context, prefix string, cfg repo.Config, records []model.ArchivedItem,
) error {
	decider, ok := accessapi.DeciderFrom(ctx)
	if !ok {
		return fmt.Errorf("archive restore destination access unavailable: %w", kernel.ErrForbidden)
	}
	target := port.Target(cfg)
	for _, record := range records {
		p := path.Join(prefix, record.Item.FullPath())
		if !decider.Allows(accessapi.ResourceArtifact, target, p, accessapi.ActionWrite) {
			return fmt.Errorf("archive restore destination is forbidden: %w", kernel.ErrForbidden)
		}
	}
	parents := make(map[string]bool)
	files := make(map[string]bool, len(records))
	for _, record := range records {
		p := path.Join(prefix, record.Item.FullPath())
		if files[p] || parents[p] {
			return fmt.Errorf("archive restore files have colliding destinations: %w", kernel.ErrInvalid)
		}
		files[p] = true
		if err := m.checkRestorePath(ctx, cfg.Key, p, false); err != nil {
			return err
		}
		for parent := path.Dir(p); parent != kernel.RootPath && !parents[parent]; parent = path.Dir(parent) {
			if files[parent] {
				return fmt.Errorf("archive restore files have colliding destinations: %w", kernel.ErrInvalid)
			}
			if err := m.checkRestorePath(ctx, cfg.Key, parent, true); err != nil {
				return err
			}
			parents[parent] = true
		}
	}
	return nil
}

func (m archiveRestorer) checkRestorePath(ctx context.Context, repo, p string, folder bool) error {
	it, err := m.store.Items().Get(ctx, repo, false, p)
	switch {
	case err == nil && folder && it.Folder || errors.Is(err, kernel.ErrNotFound):
		return nil
	case err != nil:
		return fmt.Errorf("check archive restore destination path: %w", err)
	default:
		return fmt.Errorf("archive restore destination %s/%s is occupied: %w: %w", repo, p, ErrExists, kernel.ErrConflict)
	}
}
