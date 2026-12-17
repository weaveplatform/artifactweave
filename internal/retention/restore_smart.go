package retention

import (
	"context"
	"errors"
	"fmt"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/restore"
)

// MaxSmartRestoreFiles bounds the files one Smart package restore expands to:
// retentionV2WarmRestoreArtifactLimit in 7.161.26's ConstantValues [S], and
// "The default maximum number of artifacts that can be restored in a single
// run is 10,000" [D]. The legacy restore keeps model.MaxRestoreItems.
const MaxSmartRestoreFiles = 10_000

// SmartRestore admits a Smart Archiving package restore of the versions the
// manifest names select, within the scope projectKey names: the platform
// scope for an administrator when empty, otherwise the project's current
// lifetime for its administrator.
func (m *Module) SmartRestore(ctx context.Context, projectKey string, req model.RestoreRequest) (model.ArchiveExecution, error) {
	// Authority first, as the legacy restore does, so a caller who may not
	// restore learns nothing about the cold tier from a 503.
	if _, err := m.archivedScope(ctx, projectKey); err != nil {
		return model.ArchiveExecution{}, err
	}
	if m.deps.ColdBlobs == nil || m.deps.ArchiveRestorer == nil {
		return model.ArchiveExecution{}, artapi.ErrColdTierUnavailable
	}
	p, err := kernel.RequireAuthenticated(ctx)
	if err != nil {
		return model.ArchiveExecution{}, fmt.Errorf("smart archive restore caller: %w", err)
	}
	plan, destination, err := smartRestoreDestination(req)
	if err != nil {
		return model.ArchiveExecution{}, err
	}
	service, err := m.restoreService()
	if err != nil {
		return model.ArchiveExecution{}, err
	}
	execution, err := service.Admit(ctx, model.ArchiveSmartV2, projectKey, p.CredentialReference(),
		func(ctx context.Context) ([]artapi.ArchiveRestoreUnit, restore.Destination, error) {
			scope, err := m.archivedScope(ctx, projectKey)
			if err != nil {
				return nil, destination, err
			}
			destination.ScopeIncarnation = scope.Incarnation
			if plan.Selection.Namespace, err = m.NamespaceID(ctx); err != nil {
				return nil, destination, err
			}
			plan.Selection.Scope = scope
			units, err := m.deps.ArchiveRestorer.PlanArchiveRestore(ctx, plan)
			if err != nil {
				return nil, destination, fmt.Errorf("plan smart archive restore: %w", err)
			}
			if err := withinRestoreScope(units, scope); err != nil {
				return nil, destination, err
			}
			return units, destination, nil
		})
	if err != nil {
		return model.ArchiveExecution{}, fmt.Errorf("submit smart archive restore: %w", err)
	}
	return execution, nil
}

// smartRestoreDestination follows PackageRestoreWarmRequest's fields (7.161.26
// [S]): the original location with a fallback, or a new location; the guide
// says the original "requires a fallback" [D].
func smartRestoreDestination(req model.RestoreRequest) (artapi.ArchiveRestorePlan, restore.Destination, error) {
	var plan artapi.ArchiveRestorePlan
	var status restore.Destination
	switch {
	case len(req.ManifestPaths) == 0:
		return plan, status, fmt.Errorf("manifestPaths must name at least one archived package: %w", model.ErrInvalidRestore)
	case req.ToOriginal && (req.FallbackPath == "" || req.NewPath != ""):
		return plan, status, fmt.Errorf("restoreToOriginal needs a fallbackDestinationPath and no newDestinationPath: %w", model.ErrInvalidRestore)
	case !req.ToOriginal && (req.NewPath == "" || req.FallbackPath != ""):
		return plan, status, fmt.Errorf("a restore needs restoreToOriginal or a newDestinationPath: %w", model.ErrInvalidRestore)
	}
	var err error
	plan.Selection = artapi.ArchiveRestoreSelection{Manifests: req.ManifestPaths, WholeVersion: true, MaxFiles: MaxSmartRestoreFiles}
	plan.Original, status.Configuration = req.ToOriginal, "original"
	if req.ToOriginal {
		plan.Fallback, err = restoreLocation(req.FallbackPath, "fallback")
	} else {
		plan.Target, err = restoreLocation(req.NewPath, "new")
		status.Configuration = "new"
	}
	return plan, status, err
}

// withinRestoreScope keeps a project administrator's restore inside the
// project: a destination is a repository of the project's current lifetime.
// The restore writes without per-repository deploy checks, so this is what
// keeps project administration from writing to another project.
func withinRestoreScope(units []artapi.ArchiveRestoreUnit, scope artapi.ArchivedScope) error {
	if scope.ProjectKey == "" {
		return nil
	}
	for _, unit := range units {
		for _, destination := range unit.Destinations {
			if destination.Repository != "" &&
				(destination.ProjectKey != scope.ProjectKey || destination.ProjectIncarnation != scope.Incarnation) {
				return fmt.Errorf("restore destination %s is outside project %s: %w", destination.Repository, scope.ProjectKey, model.ErrInvalidRestore)
			}
		}
	}
	return nil
}

// archivedScope authorizes the current caller for a Smart Archiving scope
// and pins its lifetime: a platform administrator for the platform scope, or
// a current administrator of an existing project.
func (m *Module) archivedScope(ctx context.Context, projectKey string) (artapi.ArchivedScope, error) {
	p, err := kernel.RequireAuthenticated(ctx)
	if err != nil {
		return artapi.ArchivedScope{}, fmt.Errorf("smart archive caller: %w", err)
	}
	authority, err := m.deps.currentAuthority(ctx, p)
	if err != nil {
		return artapi.ArchivedScope{}, err
	}
	if !authority.Allows(projectKey) {
		return artapi.ArchivedScope{}, kernel.ErrForbidden
	}
	if projectKey == "" {
		return artapi.ArchivedScope{}, nil
	}
	incarnation, err := m.deps.projectIncarnation(ctx, projectKey)
	if err != nil {
		return artapi.ArchivedScope{}, err
	}
	return artapi.ArchivedScope{ProjectKey: projectKey, Incarnation: incarnation}, nil
}

func (d Deps) projectIncarnation(ctx context.Context, projectKey string) (string, error) {
	if d.Access.Projects == nil {
		return "", fmt.Errorf("archive project authority unavailable: %w", kernel.ErrStore)
	}
	incarnation, err := d.Access.Projects.Incarnation(ctx, projectKey)
	switch {
	case errors.Is(err, kernel.ErrNotFound) || err == nil && incarnation == "":
		return "", fmt.Errorf("unknown project %q: %w", projectKey, kernel.ErrInvalid)
	case err != nil:
		return "", fmt.Errorf("read archive project incarnation: %w", err)
	}
	return incarnation, nil
}

// SearchArchivedPackages finds archived package versions in the caller's
// Smart Archiving scope. It reads only archive metadata, so it works while
// the cold tier is down.
func (m *Module) SearchArchivedPackages(
	ctx context.Context, projectKey string, q artapi.ArchivedPackageQuery,
) ([]artapi.ArchivedPackageVersion, error) {
	if m.deps.ArchivedPackages == nil {
		return nil, fmt.Errorf("archived package search unavailable: %w", kernel.ErrStore)
	}
	var out []artapi.ArchivedPackageVersion
	err := m.deps.Store.Tx(ctx, func(ctx context.Context) error {
		scope, err := m.archivedScope(ctx, projectKey)
		if err != nil {
			return err
		}
		out, err = m.deps.ArchivedPackages(ctx, scope, q)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("search archived packages: %w", err)
	}
	return out, nil
}

// GuardSmartRestoreReplay fences a keyed Smart restore before its replay:
// the caller must be signed in. Authority over the scope is checked by the
// binding's resource and on every replay, since a project administrator may
// replay only within their project.
func (m *Module) GuardSmartRestoreReplay(ctx context.Context) error {
	if _, err := kernel.RequireAuthenticated(ctx); err != nil {
		return fmt.Errorf("authorize smart archive restore replay: %w", err)
	}
	return nil
}

// AuthorizeSmartRestore makes the scope check SmartRestore makes first, for a
// keyed request's resource.
func (m *Module) AuthorizeSmartRestore(ctx context.Context, projectKey string) error {
	_, err := m.archivedScope(ctx, projectKey)
	return err
}

// ConfirmSmartRestoreReplay confirms the receipt points to a Smart restore in
// the scope the request names, which the caller must still administer.
func (m *Module) ConfirmSmartRestoreReplay(ctx context.Context, projectKey string, id int64) error {
	if _, err := m.archivedScope(ctx, projectKey); err != nil {
		return err
	}
	execution, err := m.deps.Store.Archive().Execution(ctx, id)
	if err != nil {
		return fmt.Errorf("read smart archive restore receipt execution: %w", err)
	}
	if execution.Kind != model.ExecutionRestore || execution.PolicyFamily != model.ArchiveSmartV2 || execution.ProjectKey != projectKey {
		return fmt.Errorf("smart archive restore receipt identifies another operation: %w", kernel.ErrStore)
	}
	return nil
}
