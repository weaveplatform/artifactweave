package restore

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

type leaseFence func(context.Context) error

// Execute resumes at the first uncommitted unit. A unit's hot publication
// and progress share the same final lease fence, including after restart.
func (s Service) Execute(ctx context.Context, item work.WorkItem) error {
	id, err := strconv.ParseInt(item.Key, 10, 64)
	if err != nil || id <= 0 || item.Kind != WorkKind || strconv.FormatInt(id, 10) != item.Key {
		return fmt.Errorf("invalid archive restore work reference: %w", work.ErrPermanent)
	}
	fence := func(ctx context.Context) error {
		until, err := s.Store.WorkQueue().GuardLease(ctx, item.Kind, item.Key, item.Generation)
		if err != nil {
			return fmt.Errorf("guard archive restore lease: %w", err)
		}
		if !until.After(s.now()) {
			return fmt.Errorf("expired archive restore lease: %w", kernel.ErrConflict)
		}
		return ctx.Err()
	}
	return s.resume(ctx, id, item.FinalAttempt, fence)
}

func (s Service) resume(ctx context.Context, id int64, finalAttempt bool, fence leaseFence) error {
	execution, err := s.begin(ctx, id, fence)
	if err != nil {
		return fmt.Errorf("begin archive restore work: %w", errors.Join(work.ErrUnsettled, err))
	}
	if !execution.State.Active() {
		return nil
	}
	job, err := s.Store.ArchiveRestore().Job(ctx, id)
	if err != nil {
		return fmt.Errorf("read archive restore plan: %w", errors.Join(work.ErrUnsettled, err))
	}
	if err := job.Validate(); err != nil {
		return fmt.Errorf("validate persisted archive restore plan: %w", errors.Join(work.ErrUnsettled, err))
	}
	for next := job.NextUnit; next < len(job.Units); next++ {
		if err := s.restoreUnit(ctx, execution, job, next, finalAttempt, fence); err != nil {
			return err
		}
	}
	if err := s.finish(ctx, id, fence); err != nil {
		return fmt.Errorf("finish archive restore work: %w", errors.Join(work.ErrUnsettled, err))
	}
	return nil
}

func (s Service) restoreUnit(
	ctx context.Context, execution model.ArchiveExecution, job model.ArchiveRestoreJob,
	next int, finalAttempt bool, fence leaseFence,
) error {
	unit := job.Units[next]
	err := s.Restorer.RestoreArchiveUnit(ctx, unit, artapi.ArchiveRestoreChecks{
		Authorize: func(ctx context.Context) (context.Context, error) {
			return s.Refresh(ctx, job.Credential, execution)
		},
		Record: func(ctx context.Context, destination artapi.ArchiveRestoreDestination) error {
			if err := s.recordUnit(ctx, execution.ID, next, unit, &destination, fence, ""); err != nil {
				return fmt.Errorf("record restored archive unit: %w", errors.Join(work.ErrUnsettled, err))
			}
			return nil
		},
	})
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil || errors.Is(err, work.ErrUnsettled):
		return fmt.Errorf("restore archive unit %d: %w", next, err)
	case !finalAttempt && !workerRefused(err):
		if recordErr := s.recordRetry(ctx, execution.ID, fence); recordErr != nil {
			return fmt.Errorf("record retryable restore failure: %w", errors.Join(work.ErrUnsettled, err, recordErr))
		}
		return fmt.Errorf("retry archive restore unit %d: %w", next, err)
	default:
		// The queue retry budget is spent. Settle this unit and let the rest
		// of the plan restore, keeping earlier successful units committed.
		if recordErr := s.Store.Tx(ctx, func(ctx context.Context) error {
			return s.recordUnit(ctx, execution.ID, next, unit, nil, fence, failureReason(err))
		}); recordErr != nil {
			return fmt.Errorf("settle failed restore unit: %w", errors.Join(work.ErrUnsettled, err, recordErr))
		}
		return nil
	}
}

// workerRefused reports whether a BEFORE_CREATE worker refused the unit
// (HOOK-03). The same worker answers a retry the same way, so the unit
// fails at once instead of spending the queue's retry budget.
func workerRefused(err error) bool {
	var refusal *artapi.GateRefusal
	return errors.As(err, &refusal)
}

// Failure reasons other than a worker's message. They are codes rather than
// the error's text because that text can carry store and blob-store detail,
// such as an endpoint or a driver message, which an admin's history must not
// show; the archive run's unit reasons are codes for the same reason.
const (
	reasonRefused         = "worker_refused"
	reasonAccessDenied    = "access_denied"
	reasonDestination     = "destination_changed"
	reasonBlobUnavailable = "blob_unavailable"
	reasonColdUnavailable = "cold_storage_unavailable"
	reasonRestoreFailed   = "restore_failed"
)

// failureReason is what a failed unit records: a refusing worker's own
// message, bounded, or a code for any other failure.
func failureReason(err error) string {
	var refusal *artapi.GateRefusal
	switch {
	case errors.As(err, &refusal):
		if reason := model.BoundRestoreFailureReason(refusal.Message); reason != "" {
			return reason
		}
		return reasonRefused
	case errors.Is(err, artapi.ErrColdTierUnavailable):
		return reasonColdUnavailable
	case errors.Is(err, blob.ErrNotFound):
		return reasonBlobUnavailable
	case errors.Is(err, kernel.ErrForbidden), errors.Is(err, kernel.ErrBadCredentials), errors.Is(err, kernel.ErrUnauthenticated):
		return reasonAccessDenied
	case errors.Is(err, kernel.ErrConflict), errors.Is(err, kernel.ErrNotFound):
		return reasonDestination
	default:
		return reasonRestoreFailed
	}
}

func (s Service) begin(ctx context.Context, id int64, fence leaseFence) (model.ArchiveExecution, error) {
	var execution model.ArchiveExecution
	err := s.update(ctx, id, fence, func(current *model.ArchiveExecution) bool {
		if current.State == model.ExecutionPending {
			current.State = model.ExecutionInProgress
			execution = *current
			return true
		}
		execution = *current
		return false
	})
	return execution, err
}

func (s Service) finish(ctx context.Context, id int64, fence leaseFence) error {
	return s.update(ctx, id, fence, func(execution *model.ArchiveExecution) bool {
		switch {
		case execution.Failed == 0:
			execution.State = model.ExecutionComplete
		case execution.Completed == 0:
			execution.State = model.ExecutionFailed
		default:
			execution.State = model.ExecutionCompleteWithErrors
		}
		execution.Finished = s.now()
		return true
	})
}

func (s Service) recordRetry(ctx context.Context, id int64, fence leaseFence) error {
	return s.update(ctx, id, fence, func(execution *model.ArchiveExecution) bool {
		execution.State = model.ExecutionInProgressWithErrors
		return true
	})
}

func (s Service) update(ctx context.Context, id int64, fence leaseFence, change func(*model.ArchiveExecution) bool) error {
	err := s.Store.Tx(ctx, func(ctx context.Context) error {
		execution, err := s.execution(ctx, id)
		if err != nil {
			return err
		}
		if change(&execution) {
			if err := s.Store.Archive().UpdateExecution(ctx, execution); err != nil {
				return fmt.Errorf("update archive restore state: %w", err)
			}
		}
		return s.publication(ctx, fence)
	})
	if err != nil {
		return fmt.Errorf("settle archive restore state: %w", err)
	}
	return nil
}

func (s Service) execution(ctx context.Context, id int64) (model.ArchiveExecution, error) {
	execution, err := s.Store.Archive().Execution(ctx, id)
	if err != nil {
		return execution, fmt.Errorf("read archive restore execution: %w", err)
	}
	if execution.Kind != model.ExecutionRestore {
		return execution, fmt.Errorf("execution %d is not an archive restore: %w", id, kernel.ErrStore)
	}
	return execution, nil
}

func (s Service) publication(ctx context.Context, fence leaseFence) error {
	if err := tx.CheckPublication(ctx); err != nil {
		return fmt.Errorf("settle archive restore publication: %w", err)
	}
	principal, _ := kernel.FromContext(ctx)
	if err := tx.BeforeCommit(ctx, func(ctx context.Context) error {
		if !principal.TokenExpires.IsZero() && !principal.TokenExpires.After(s.now()) {
			return fmt.Errorf("archive restore credential expired: %w", kernel.ErrBadCredentials)
		}
		return fence(ctx)
	}); err != nil {
		return fmt.Errorf("register archive restore publication fence: %w", err)
	}
	return nil
}
