package restore

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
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
}

// Service coordinates admission and queued restore execution.
type Service struct {
	Store    Store
	Restorer artapi.ArchiveRestorer
	Refresh  func(context.Context, kernel.CredentialReference, model.ArchiveExecution) (context.Context, error)
	Now      func() time.Time
}

// Plan is the metadata-only resolution performed inside admission's
// transaction, under the caller's current authority and before queue work.
type Plan func(ctx context.Context) ([]artapi.ArchiveRestoreUnit, Destination, error)

// Admit publishes the run and its plan atomically. The queue payload is empty
// because the execution ID in its key already identifies the entire job.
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

func (s Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC().Truncate(time.Microsecond)
	}
	return time.Now().UTC().Truncate(time.Microsecond)
}
