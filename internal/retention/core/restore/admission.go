package restore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/retention/core/caller"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/port"
)

// WorkKind is registered with the durable queue at startup.
const WorkKind = "archive.restore"

// Store joins executions, private restore plans and the work queue.
type Store interface {
	tx.Runner
	Archive() port.ArchiveStore
	ArchiveRestore() port.ArchiveRestoreStore
	WorkQueue() work.WorkQueue
}

// Destination records the rule and, when uniform, the actual destination
// reported for a restore execution. Mixed distinguishes a run that restored
// into several locations from one that has yet to publish its first unit.
type Destination struct {
	Configuration string `json:"configuration"`
	Path          string `json:"path,omitempty"`
	Mixed         bool   `json:"mixed,omitempty"`
	// ScopeIncarnation is the lifetime of a project-scoped Smart restore's
	// project. It is never reported; it keeps a recreated project's
	// administrators from continuing or reading the earlier project's restore.
	ScopeIncarnation string `json:"scope_incarnation,omitempty"`
}

// Planner resolves a restore request to its units from archive metadata.
type Planner interface {
	PlanArchiveRestore(ctx context.Context, request artapi.ArchiveRestorePlan) ([]artapi.ArchiveRestoreUnit, error)
}

// ProjectIncarnations reads the lifetime a project-scoped restore is pinned
// to. The access module's project contract supplies it.
type ProjectIncarnations interface {
	Incarnation(ctx context.Context, projectKey string) (string, error)
}

// Service coordinates admission and queued restore execution.
type Service struct {
	// Store is nil when the module's store keeps no restore plans. The rules
	// that need plans refuse at the point they reach for them, after the
	// authority and request checks, so a refused caller learns nothing new.
	Store    Store
	Restorer artapi.ArchiveRestorer
	Refresh  func(context.Context, kernel.CredentialReference, model.ArchiveExecution) (context.Context, error)
	Now      func() time.Time

	// Records is the module's store as every composition supplies it. The
	// archived-package search and the replay confirmations read through it,
	// so they answer even where Store is nil.
	Records port.Store
	// Planner is nil when the server has no archive restore contract.
	Planner Planner
	// ColdAvailable is false when the server has no configured archive tier.
	ColdAvailable bool
	// NamespaceID reads the archive namespace established at startup.
	NamespaceID func(context.Context) (string, error)
	Callers     caller.Service
	// Projects is nil when the server is composed without access projects.
	Projects ProjectIncarnations
	// ArchivedPackages searches the Smart Archiving manifest records.
	ArchivedPackages artapi.ArchivedPackageSearch
}

// Ready reports whether the store keeps restore plans.
func (s Service) Ready() error {
	if s.Store == nil {
		return fmt.Errorf("archive restore persistence is unavailable: %w", kernel.ErrStore)
	}
	return nil
}

// Plan is the metadata-only resolution performed inside admission's
// transaction, under the caller's current authority and before queue work.
type Plan func(ctx context.Context) ([]artapi.ArchiveRestoreUnit, Destination, error)

// Admit publishes the run and its plan atomically. The queue payload is empty
// because the execution ID in its key already identifies the entire job.
//
// A Smart restore whose selection expands past its file limit is still
// admitted, as a run that has already failed with nothing restored: the guide
// says the restore "terminates" over the limit, and the run's summary is where
// a caller sees it [D]. A legacy restore keeps refusing such a request.
func (s Service) Admit(
	ctx context.Context, family model.ArchiveFamily, project string, credential kernel.CredentialReference, plan Plan,
) (model.ArchiveExecution, error) {
	execution := model.ArchiveExecution{
		Kind: model.ExecutionRestore, State: model.ExecutionPending,
		PolicyFamily: family, ProjectKey: project, Started: s.now(), TriggeredBy: credential.Name,
	}
	err := s.Store.Tx(ctx, func(ctx context.Context) error {
		current, err := s.Refresh(ctx, credential, execution)
		if err != nil {
			return fmt.Errorf("authorize archive restore: %w", err)
		}
		units, destination, err := plan(current)
		if family == model.ArchiveSmartV2 && errors.Is(err, artapi.ErrArchiveRestoreLimit) {
			return s.admitFailed(ctx, &execution, destination)
		}
		if err != nil {
			return err
		}
		execution.Total, execution.TotalBytes, err = model.RestoreTotals(units)
		if err != nil {
			return fmt.Errorf("count archive restore files: %w", err)
		}
		execution.Destination, err = json.Marshal(destination)
		if err != nil {
			return fmt.Errorf("record archive restore destination: %w", err)
		}
		execution, err = s.Store.Archive().CreateExecution(ctx, execution)
		if err != nil {
			return fmt.Errorf("create archive restore execution: %w", err)
		}
		if err := s.Store.ArchiveRestore().Create(ctx, model.ArchiveRestoreJob{
			ExecutionID: execution.ID, Credential: credential, Units: units,
		}); err != nil {
			return fmt.Errorf("persist archive restore plan: %w", err)
		}
		if err := s.Store.WorkQueue().Enqueue(ctx, WorkKind, strconv.FormatInt(execution.ID, 10), nil, s.now()); err != nil {
			return fmt.Errorf("enqueue archive restore: %w", err)
		}
		return nil
	})
	if err != nil {
		return model.ArchiveExecution{}, fmt.Errorf("admit archive restore: %w", err)
	}
	return execution, nil
}

func (s Service) admitFailed(ctx context.Context, execution *model.ArchiveExecution, destination Destination) error {
	var err error
	execution.State, execution.Finished = model.ExecutionFailed, s.now()
	if execution.Destination, err = json.Marshal(destination); err != nil {
		return fmt.Errorf("record archive restore destination: %w", err)
	}
	if *execution, err = s.Store.Archive().CreateExecution(ctx, *execution); err != nil {
		return fmt.Errorf("create failed archive restore execution: %w", err)
	}
	return nil
}

func (s Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC().Truncate(time.Microsecond)
	}
	return time.Now().UTC().Truncate(time.Microsecond)
}
