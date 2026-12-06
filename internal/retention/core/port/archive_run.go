package port

import (
	"context"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

// ArchiveRunPersistence supplies private run state alongside public executions.
type ArchiveRunPersistence interface {
	Store
	InTx(context.Context) bool
	ArchiveRuns() ArchiveRunsStore
}

// ArchiveRunsStore keeps the private cursor and per-unit outcomes of archive
// runs, alongside the public execution row. Mutation callers join the
// project guard transaction, and fence the queue lease after all writes.
type ArchiveRunsStore interface {
	PutScheduleOwner(context.Context, model.ArchiveFamily, string, model.ArchiveScheduleOwner) error
	ScheduleOwner(context.Context, model.ArchiveFamily, string) (model.ArchiveScheduleOwner, error)
	DeleteScheduleOwner(context.Context, model.ArchiveFamily, string) error

	// CreateRun inserts an admission once, enforcing occurrence uniqueness.
	CreateRun(context.Context, model.ArchiveRunState) error
	// Run locks the run cursor when called within a write transaction.
	Run(context.Context, int64) (model.ArchiveRunState, error)
	RunForOccurrence(context.Context, string) (int64, error)
	// UpdateRun changes the lifecycle fields without replacing admission facts.
	UpdateRun(context.Context, model.ArchiveRunState) error

	CreateUnit(context.Context, model.ArchiveRunUnit) error
	Unit(context.Context, int64, int64) (model.ArchiveRunUnit, error)
	// SettleUnit changes a pending outcome once, or returns kernel.ErrConflict.
	SettleUnit(context.Context, model.ArchiveRunUnit) error
	// Units pages retained unit outcomes by ordinal.
	Units(context.Context, int64, kernel.Page) ([]model.ArchiveRunUnit, string, error)
	// CountUnitOutcomes counts archived or dry-run units and failed units for one run.
	CountUnitOutcomes(ctx context.Context, id int64) (processed, failed int64, err error)
}
