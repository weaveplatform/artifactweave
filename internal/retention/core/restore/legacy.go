package restore

import (
	"context"
	"fmt"
	"strings"
	"time"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

// LegacyRestore admits a cold storage restore under the current platform admin.
func (s Service) LegacyRestore(ctx context.Context, req model.RestoreRequest) (model.ArchiveExecution, error) {
	if !s.ColdAvailable || s.Planner == nil {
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
	if err := s.Ready(); err != nil {
		return model.ArchiveExecution{}, err
	}
	execution, err := s.Admit(ctx, model.ArchiveRetentionV1, "", p.CredentialReference(),
		func(ctx context.Context) ([]artapi.ArchiveRestoreUnit, Destination, error) {
			ns, err := s.NamespaceID(ctx)
			if err != nil {
				return nil, destination, err
			}
			plan.Selection.Paths, err = LegacySources(ns, req.Items, req.AddNamespace)
			if err != nil {
				return nil, destination, fmt.Errorf("parse legacy archive restore source: %w", err)
			}
			units, err := s.Planner.PlanArchiveRestore(ctx, plan)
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

func legacyRestoreDestination(req model.RestoreRequest) (artapi.ArchiveRestorePlan, Destination, error) {
	var plan artapi.ArchiveRestorePlan
	var status Destination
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
func (s Service) RestoreHistory(ctx context.Context, from, to time.Time) (*kernel.Pages[model.ArchiveExecution], error) {
	if _, err := kernel.RequireAdmin(ctx); err != nil {
		return nil, fmt.Errorf("legacy archive restore history: %w", err)
	}
	if err := s.Ready(); err != nil {
		return nil, err
	}
	rows, err := s.History(from, to)
	if err != nil {
		return nil, fmt.Errorf("read legacy archive restore history: %w", err)
	}
	return rows, nil
}

// RestoreFailures returns why each failed unit of a restore failed, for the
// restore history (#2297).
func (s Service) RestoreFailures(ctx context.Context, id int64) ([]FailedUnit, error) {
	if _, err := kernel.RequireAdmin(ctx); err != nil {
		return nil, fmt.Errorf("legacy archive restore failures: %w", err)
	}
	if err := s.Ready(); err != nil {
		return nil, err
	}
	failures, err := s.Failures(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("read legacy archive restore failures: %w", err)
	}
	return failures, nil
}

// GuardLegacyRestoreReplay refreshes the platform administrator within the
// receipt transaction, before the replay claim or any restore locks.
func (s Service) GuardLegacyRestoreReplay(ctx context.Context) error {
	p, err := kernel.RequireAdmin(ctx)
	if err != nil {
		return fmt.Errorf("authorize legacy archive restore replay: %w", err)
	}
	_, err = s.RefreshCaller(ctx, p.CredentialReference(), model.ArchiveExecution{})
	return err
}

// ConfirmLegacyRestoreReplay confirms the receipt points to a legacy restore.
// The receipt transaction already holds the current authority fence.
func (s Service) ConfirmLegacyRestoreReplay(ctx context.Context, id int64) error {
	execution, err := s.Records.Archive().Execution(ctx, id)
	if err != nil {
		return fmt.Errorf("read legacy archive restore receipt execution: %w", err)
	}
	if execution.Kind != model.ExecutionRestore || execution.PolicyFamily != model.ArchiveRetentionV1 {
		return fmt.Errorf("legacy archive restore receipt identifies another operation: %w", kernel.ErrStore)
	}
	return nil
}
