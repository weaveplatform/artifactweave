package archive

import (
	"context"
	"fmt"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

// SmartRunSummary contains the execution and its admitted policy, without the
// private credential or project incarnation used to authorize the report.
type SmartRunSummary struct {
	Run        model.ArchiveExecution
	Policy     *model.ArchivePolicy
	ObservedAt time.Time
	Counts     *SmartRunCounts
}

// SmartRunCounts describes selected package versions and their durable outcomes.
type SmartRunCounts struct {
	Total     int64
	Processed int64
	Failed    int64
}

// SmartReportPage contains a bounded page of one terminal run's frozen outcomes.
type SmartReportPage struct {
	Units     []model.ArchiveRunUnit
	Next      string
	UnitCount int64
	Reason    model.ArchiveRunReason
}

// SmartSummary reads only a smart archive execution under its original scope.
func (s Runs) SmartSummary(ctx context.Context, id int64) (SmartRunSummary, error) {
	var out SmartRunSummary
	err := s.readSmartReport(ctx, id, func(ctx context.Context, run model.ArchiveExecution, state model.ArchiveRunState) error {
		out.Run, out.ObservedAt = run, s.now()
		if state.RunID != 0 {
			processed, failed, err := s.Store.ArchiveRuns().CountUnitOutcomes(ctx, run.ID)
			if err != nil {
				return fmt.Errorf("read smart archive summary counts: %w", err)
			}
			out.Counts = &SmartRunCounts{Total: state.UnitCount, Processed: processed, Failed: failed}
			out.Policy = &state.Snapshot.Policy
		}
		// Scheduled work uses its enabling credential, but the scheduler
		// triggered the run. Match the cleanup report's public actor.
		if state.Occurrence != "" {
			out.Run.TriggeredBy = "system"
		}
		return nil
	})
	return out, err
}

// SmartOutcomes authorizes the original run, checks the requested policy
// identity and terminal state, and reads a page under that same guard.
func (s Runs) SmartOutcomes(ctx context.Context, key string, id int64, page kernel.Page) (SmartReportPage, error) {
	var out SmartReportPage
	err := s.readSmartReport(ctx, id, func(ctx context.Context, run model.ArchiveExecution, state model.ArchiveRunState) error {
		if key != run.PolicyKey || state.RunID == 0 {
			return kernel.ErrNotFound
		}
		switch run.State {
		case model.ExecutionComplete, model.ExecutionCompleteWithErrors, model.ExecutionFailed:
		default:
			return kernel.ErrNotFound
		}
		units, next, err := s.Store.ArchiveRuns().Units(ctx, run.ID, page)
		if err != nil {
			return fmt.Errorf("read smart archive report outcomes: %w", err)
		}
		if next != "" && (next == page.After || len(units) == 0) {
			return fmt.Errorf("smart archive report page did not advance: %w", kernel.ErrStore)
		}
		out = SmartReportPage{Units: units, Next: next, UnitCount: state.UnitCount, Reason: state.Reason}
		return nil
	})
	return out, err
}

func (s Runs) readSmartReport(ctx context.Context, id int64,
	read func(context.Context, model.ArchiveExecution, model.ArchiveRunState) error,
) error {
	return s.guarded(ctx, func(ctx context.Context) error {
		a, err := s.authority(ctx, nil)
		if err != nil {
			return err
		}
		run, err := s.readRunRecord(ctx, model.ArchiveSmartV2, id)
		if err != nil {
			return err
		}
		state, err := s.authorizedRunState(ctx, a, run)
		if err != nil {
			return err
		}
		return read(ctx, run, state)
	})
}
