package port

import (
	"context"

	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

// ArchiveRestoreStore keeps private work apart from the public execution.
type ArchiveRestoreStore interface {
	// Create inserts the work snapshot in the same transaction as the
	// execution and queue admission.
	Create(context.Context, model.ArchiveRestoreJob) error
	// Job reads the immutable plan and current position for the worker.
	Job(context.Context, int64) (model.ArchiveRestoreJob, error)
	// Advance increments next_unit if it still equals expected, in the
	// same transaction as the unit's outcome. ErrConflict for a stale cursor.
	Advance(ctx context.Context, executionID int64, expected int) error
	// Fail records why a unit failed, in the same transaction as the
	// Advance past it. ErrConflict when the unit already has a reason.
	Fail(ctx context.Context, executionID int64, failure model.ArchiveRestoreFailure) error
	// Failures reads an execution's failure reasons in unit order; none for
	// an execution without a plan.
	Failures(ctx context.Context, executionID int64) ([]model.ArchiveRestoreFailure, error)
}
