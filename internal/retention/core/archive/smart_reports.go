package archive

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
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

// SmartSummary reads a smart archive execution, or the Smart package restore
// whose runSummaryId it is, under its original scope.
func (s Runs) SmartSummary(ctx context.Context, id int64) (SmartRunSummary, error) {
	var out SmartRunSummary
	restored := func(ctx context.Context, a RunAuthority, run model.ArchiveExecution) error {
		return s.smartRestoreSummary(ctx, a, run, &out)
	}
	err := s.readSmartReport(ctx, id, restored, func(ctx context.Context, run model.ArchiveExecution, state model.ArchiveRunState) error {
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
	err := s.readSmartReport(ctx, id, nil, func(ctx context.Context, run model.ArchiveExecution, state model.ArchiveRunState) error {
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
	restored func(context.Context, RunAuthority, model.ArchiveExecution) error,
	read func(context.Context, model.ArchiveExecution, model.ArchiveRunState) error,
) error {
	return s.guarded(ctx, func(ctx context.Context) error {
		a, err := s.authority(ctx, nil)
		if err != nil {
			return err
		}
		if restored != nil {
			run, err := s.Store.Archive().Execution(ctx, id)
			if err == nil && run.Kind == model.ExecutionRestore && run.PolicyFamily == model.ArchiveSmartV2 {
				return restored(ctx, a, run)
			}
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

// smartRestoreSummary reports a Smart package restore by the runSummaryId its
// admission answered, which 7.161.26 keeps in the same run-summary table as
// archive runs (RetentionRunSummary) [S]. The counts are package versions, as
// for an archive run. The generated policy name uses the
// retention_restore_package_ prefix of the source's constants; the exact name
// and the absent run configuration are [I].
func (s Runs) smartRestoreSummary(ctx context.Context, a RunAuthority, run model.ArchiveExecution, out *SmartRunSummary) error {
	if !a.Allows(run.ProjectKey) {
		return kernel.ErrForbidden
	}
	if !a.Allows("") {
		incarnation, err := currentProject(ctx, run.ProjectKey, s.ProjectIncarnation)
		if err != nil {
			return err
		}
		var recorded struct {
			ScopeIncarnation string `json:"scope_incarnation"`
		}
		if json.Unmarshal(run.Destination, &recorded) != nil || recorded.ScopeIncarnation != incarnation {
			return kernel.ErrForbidden
		}
	}
	out.Run, out.ObservedAt = run, s.now()
	out.Run.PolicyKey = "retention_restore_package_" + strconv.FormatInt(run.ID, 10)
	out.Counts = &SmartRunCounts{}
	if s.Restores == nil {
		return nil
	}
	job, err := s.Restores.Job(ctx, run.ID)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		// A restore refused over its file limit failed before it had a plan.
		return nil
	case err != nil:
		return fmt.Errorf("read smart restore plan: %w", err)
	}
	failures, err := s.Restores.Failures(ctx, run.ID)
	if err != nil {
		return fmt.Errorf("read smart restore failures: %w", err)
	}
	failed := int64(len(failures))
	out.Counts = &SmartRunCounts{Total: int64(len(job.Units)), Processed: int64(job.NextUnit) - failed, Failed: failed}
	return nil
}
