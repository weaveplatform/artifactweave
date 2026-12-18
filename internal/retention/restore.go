package retention

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/restore"
)

func (m *Module) restoreService() (restore.Service, error) {
	store, ok := m.deps.Store.(restore.Store)
	if !ok {
		return restore.Service{}, fmt.Errorf("archive restore persistence is unavailable: %w", kernel.ErrStore)
	}
	return restore.Service{Store: store, Restorer: m.deps.ArchiveRestorer, Refresh: m.refreshRestoreCaller}, nil
}

// refreshRestoreCaller rechecks the admitted credential before each unit. A
// legacy restore needs a platform administrator; a project-scoped Smart
// restore accepts the project's administrator while the project keeps the
// lifetime it was admitted under.
func (m *Module) refreshRestoreCaller(
	ctx context.Context, credential kernel.CredentialReference, execution model.ArchiveExecution,
) (context.Context, error) {
	if err := model.ValidateCleanupCredential(credential); err != nil {
		return ctx, fmt.Errorf("archive restore credential: %w", err)
	}
	current, err := m.deps.currentAuthority(ctx, credential.Principal())
	if err != nil {
		return ctx, fmt.Errorf("read current archive restore authority: %w", err)
	}
	if current.decider.IsAdmin() {
		return accessapi.WithCaller(ctx, current.principal, current.decider), nil
	}
	if execution.PolicyFamily != model.ArchiveSmartV2 || execution.ProjectKey == "" || !current.Allows(execution.ProjectKey) {
		return ctx, fmt.Errorf("archive restore requires platform or project administration: %w", kernel.ErrForbidden)
	}
	if len(execution.Destination) != 0 {
		var recorded restore.Destination
		if err := json.Unmarshal(execution.Destination, &recorded); err != nil {
			return ctx, fmt.Errorf("read archive restore scope: %w", kernel.ErrStore)
		}
		incarnation, err := m.deps.projectIncarnation(ctx, execution.ProjectKey)
		if err != nil {
			return ctx, err
		}
		if recorded.ScopeIncarnation != incarnation {
			return ctx, fmt.Errorf("archive restore project was recreated: %w", kernel.ErrForbidden)
		}
	}
	return accessapi.WithCaller(ctx, current.principal, current.decider), nil
}

// RegisterRestoreWork binds the restore queue kind before starting workers.
func (m *Module) RegisterRestoreWork(queue *work.Queue) error {
	if m.deps.ArchiveRestorer == nil || m.deps.ColdBlobs == nil {
		// Keep accepted work durable if the operator temporarily disables
		// cold storage. It becomes eligible when the tier returns.
		return nil
	}
	service, err := m.restoreService()
	if err != nil {
		return err
	}
	if err := queue.Handle(restore.WorkKind, service.Execute); err != nil {
		return fmt.Errorf("register archive restore worker: %w", err)
	}
	return nil
}

// LegacyRestore admits a cold storage restore under the current platform admin.
func (m *Module) LegacyRestore(ctx context.Context, req model.RestoreRequest) (model.ArchiveExecution, error) {
	if m.deps.ColdBlobs == nil || m.deps.ArchiveRestorer == nil {
		return model.ArchiveExecution{}, artapi.ErrColdTierUnavailable
	}
	p, err := kernel.RequireAdmin(ctx)
	if err != nil {
		return model.ArchiveExecution{}, fmt.Errorf("legacy archive restore caller: %w", err)
	}
	plan, destination, err := legacyRestoreDestination(req)
	if err != nil {
		return model.ArchiveExecution{}, err
	}
	service, err := m.restoreService()
	if err != nil {
		return model.ArchiveExecution{}, err
	}
	execution, err := service.Admit(ctx, model.ArchiveRetentionV1, "", p.CredentialReference(),
		func(ctx context.Context) ([]artapi.ArchiveRestoreUnit, restore.Destination, error) {
			ns, err := m.NamespaceID(ctx)
			if err != nil {
				return nil, destination, err
			}
			plan.Selection.Paths, err = restore.LegacySources(ns, req.Items, req.AddNamespace)
			if err != nil {
				return nil, destination, fmt.Errorf("parse legacy archive restore source: %w", err)
			}
			units, err := m.deps.ArchiveRestorer.PlanArchiveRestore(ctx, plan)
			if err != nil {
				return nil, destination, fmt.Errorf("plan legacy archive restore: %w", err)
			}
			return units, destination, nil
		})
	if err != nil {
		return model.ArchiveExecution{}, fmt.Errorf("submit legacy archive restore: %w", err)
	}
	return execution, nil
}

func legacyRestoreDestination(req model.RestoreRequest) (artapi.ArchiveRestorePlan, restore.Destination, error) {
	var plan artapi.ArchiveRestorePlan
	var status restore.Destination
	if err := req.Validate(); err != nil {
		return plan, status, fmt.Errorf("validate legacy archive restore request: %w", err)
	}
	if req.NewPath != "" || len(req.ManifestPaths) != 0 || req.ToOriginal && req.CentralPath != "" ||
		!req.ToOriginal && (req.CentralPath == "" || req.FallbackPath != "") {
		return plan, status, fmt.Errorf("legacy archive restore destination fields conflict: %w", model.ErrInvalidRestore)
	}
	plan.Original = req.ToOriginal
	plan.Selection.WholeVersion = req.Type == model.RestorePackage
	plan.Selection.MaxFiles = model.MaxRestoreItems
	status.Configuration = "original"
	if !req.ToOriginal {
		if strings.Contains(req.CentralPath, "/") || !validRestoreRepository(req.CentralPath) {
			return plan, status, fmt.Errorf("central restore destination must be a repository key: %w", model.ErrInvalidRestore)
		}
		plan.Target = artapi.ArchiveRestoreLocation{Repository: req.CentralPath, Rule: "central"}
		status.Configuration = "central"
	}
	if req.FallbackPath != "" {
		var err error
		if plan.Fallback, err = restoreLocation(req.FallbackPath, "fallback"); err != nil {
			return plan, status, err
		}
	}
	return plan, status, nil
}

// restoreLocation parses a destination path: a repository key, then an
// optional folder prefix.
func restoreLocation(raw, rule string) (artapi.ArchiveRestoreLocation, error) {
	key, prefix, hasPrefix := strings.Cut(raw, "/")
	if !validRestoreRepository(key) {
		return artapi.ArchiveRestoreLocation{}, fmt.Errorf("%s restore destination must start with a repository key: %w", rule, model.ErrInvalidRestore)
	}
	if hasPrefix {
		_, _, _, err := kernel.SplitItemPath(prefix)
		if err != nil || strings.HasPrefix(prefix, "/") || strings.HasSuffix(prefix, "/") {
			return artapi.ArchiveRestoreLocation{}, fmt.Errorf("invalid %s restore path prefix: %w", rule, model.ErrInvalidRestore)
		}
	}
	return artapi.ArchiveRestoreLocation{Repository: key, Prefix: prefix, Rule: rule}, nil
}

func validRestoreRepository(key string) bool {
	return key != "" && key != "." && key != ".." && !strings.ContainsAny(key, "/\\:\x00") && strings.TrimSpace(key) == key
}

// RestoreHistory returns restore executions independently of the blob tiers.
func (m *Module) RestoreHistory(ctx context.Context, from, to time.Time) (*kernel.Pages[model.ArchiveExecution], error) {
	if _, err := kernel.RequireAdmin(ctx); err != nil {
		return nil, fmt.Errorf("legacy archive restore history: %w", err)
	}
	service, err := m.restoreService()
	if err != nil {
		return nil, err
	}
	rows, err := service.History(from, to)
	if err != nil {
		return nil, fmt.Errorf("read legacy archive restore history: %w", err)
	}
	return rows, nil
}

// RestoreFailures returns why each failed unit of a restore failed, for the
// restore history (#2297).
func (m *Module) RestoreFailures(ctx context.Context, id int64) ([]restore.FailedUnit, error) {
	if _, err := kernel.RequireAdmin(ctx); err != nil {
		return nil, fmt.Errorf("legacy archive restore failures: %w", err)
	}
	service, err := m.restoreService()
	if err != nil {
		return nil, err
	}
	failures, err := service.Failures(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("read legacy archive restore failures: %w", err)
	}
	return failures, nil
}

// GuardLegacyRestoreReplay refreshes the platform administrator within the
// receipt transaction, before the replay claim or any restore locks.
func (m *Module) GuardLegacyRestoreReplay(ctx context.Context) error {
	p, err := kernel.RequireAdmin(ctx)
	if err != nil {
		return fmt.Errorf("authorize legacy archive restore replay: %w", err)
	}
	_, err = m.refreshRestoreCaller(ctx, p.CredentialReference(), model.ArchiveExecution{})
	return err
}

// ConfirmLegacyRestoreReplay confirms the receipt points to a legacy restore.
// The receipt transaction already holds the current authority fence.
func (m *Module) ConfirmLegacyRestoreReplay(ctx context.Context, id int64) error {
	execution, err := m.deps.Store.Archive().Execution(ctx, id)
	if err != nil {
		return fmt.Errorf("read legacy archive restore receipt execution: %w", err)
	}
	if execution.Kind != model.ExecutionRestore || execution.PolicyFamily != model.ArchiveRetentionV1 {
		return fmt.Errorf("legacy archive restore receipt identifies another operation: %w", kernel.ErrStore)
	}
	return nil
}
