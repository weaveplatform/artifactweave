package storetest

import (
	"context"
	"fmt"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/port"
)

func testArchiveRunState(t *testing.T, s port.ArchiveRunPersistence) {
	ctx := t.Context()
	runs := s.ArchiveRuns()
	execution := storekit.Get[model.ArchiveExecution](t)(s.Archive().CreateExecution(
		ctx, model.ArchiveExecution{Kind: model.ExecutionArchive, PolicyFamily: model.ArchiveSmartV2},
	))
	run := model.ArchiveRunState{
		RunID: execution.ID, Occurrence: "scheduled-archive-001", NextUnit: 1,
		Snapshot: model.ArchiveRunSnapshot{
			Policy:     model.ArchivePolicy{Family: model.ArchiveSmartV2, Key: "docker", Generation: "generation", Criteria: []byte(`{"keepLastNVersions":3}`)},
			Caller:     kernel.CredentialReference{Name: "owner", TokenID: "original"},
			SelectedAt: storekit.At(1),
		},
	}
	invalidRun := run
	invalidRun.NextUnit = 2
	storekit.WantErr(t, runs.CreateRun(ctx, invalidRun), kernel.ErrInvalid)
	_, err := runs.Run(ctx, run.RunID)
	storekit.WantErr(t, err, kernel.ErrNotFound)

	missingRun := run
	missingRun.RunID = run.RunID + 1
	storekit.WantErr(t, runs.CreateRun(ctx, missingRun), kernel.ErrNotFound)
	_, err = runs.RunForOccurrence(ctx, run.Occurrence)
	storekit.WantErr(t, err, kernel.ErrNotFound)

	storekit.Must(t, runs.CreateRun(ctx, run))
	storekit.WantErr(t, runs.CreateRun(ctx, run), kernel.ErrConflict)
	storekit.Same(t, "occurrence", run.RunID, storekit.Get[int64](t)(runs.RunForOccurrence(ctx, run.Occurrence)))
	second := storekit.Get[model.ArchiveExecution](t)(s.Archive().CreateExecution(
		ctx, model.ArchiveExecution{Kind: model.ExecutionArchive, PolicyFamily: model.ArchiveSmartV2},
	))
	dupe := run
	dupe.RunID = second.ID
	storekit.WantErr(t, runs.CreateRun(ctx, dupe), kernel.ErrConflict)

	unit := model.ArchiveRunUnit{
		RunID: run.RunID, Ordinal: 1, State: model.ArchiveUnitPending,
		Candidate: model.ArchiveCandidate{Items: []model.ArchiveCandidateItem{{ID: 10, Repository: "test", Path: "file", Size: 7}}},
	}
	invalidUnit := unit
	invalidUnit.State = model.ArchiveUnitMoved
	storekit.WantErr(t, runs.CreateUnit(ctx, invalidUnit), kernel.ErrInvalid)
	_, err = runs.Unit(ctx, run.RunID, unit.Ordinal)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	storekit.WantErr(t, runs.SettleUnit(ctx, unit), kernel.ErrInvalid)

	secondUnit := unit
	secondUnit.Ordinal = 2
	storekit.Must(t, runs.CreateUnit(ctx, secondUnit))
	storekit.Must(t, runs.CreateUnit(ctx, unit))
	storekit.WantErr(t, runs.CreateUnit(ctx, unit), kernel.ErrConflict)
	other := unit
	other.RunID = second.ID
	storekit.WantErr(t, runs.CreateUnit(ctx, other), kernel.ErrNotFound)

	unit.State = model.ArchiveUnitMoved
	rollback := s.Tx(ctx, func(ctx context.Context) error {
		if err := runs.SettleUnit(ctx, unit); err != nil {
			return fmt.Errorf("settle archive unit in rollback test: %w", err)
		}
		return kernel.ErrForbidden
	})
	storekit.WantErr(t, rollback, kernel.ErrForbidden)
	pending := storekit.Get[model.ArchiveRunUnit](t)(runs.Unit(ctx, run.RunID, 1))
	storekit.Same(t, "rollback unit outcome", model.ArchiveUnitPending, pending.State)
	storekit.Must(t, runs.SettleUnit(ctx, unit))
	storekit.WantErr(t, runs.SettleUnit(ctx, unit), kernel.ErrConflict)

	invalidRun = run
	invalidRun.NextUnit = 0
	storekit.WantErr(t, runs.UpdateRun(ctx, invalidRun), kernel.ErrInvalid)
	storekit.WantErr(t, runs.UpdateRun(ctx, missingRun), kernel.ErrNotFound)
	storekit.Same(t, "refused cursor changes preserve run", run, storekit.Get[model.ArchiveRunState](t)(runs.Run(ctx, run.RunID)))

	for _, cursor := range []string{"%", kernel.Cursor("1", "2"), kernel.Cursor("text")} {
		rows, next, err := runs.Units(ctx, run.RunID, kernel.Page{After: cursor})
		storekit.WantErr(t, err, kernel.ErrInvalidCursor)
		storekit.Same(t, "invalid cursor returns no partial report", 0, len(rows))
		storekit.Same(t, "invalid cursor cannot be continued", "", next)
	}

	update := run
	update.Selected, update.UnitCount, update.NextUnit = true, 2, 2
	update.Occurrence = "changed-attempt"
	update.Snapshot.Caller.Name = "changed-attempt"
	storekit.Must(t, runs.UpdateRun(ctx, update))
	run.Selected, run.UnitCount, run.NextUnit = update.Selected, update.UnitCount, update.NextUnit
	storekit.Same(t, "immutable run snapshot", run, storekit.Get[model.ArchiveRunState](t)(runs.Run(ctx, run.RunID)))
	paged := storekit.Pages(t, 1, func(p kernel.Page) ([]model.ArchiveRunUnit, string, error) {
		return runs.Units(ctx, run.RunID, p)
	})
	storekit.Same(t, "unit report pages", []model.ArchiveRunUnit{unit, secondUnit}, paged)
	checkArchiveOutcomeCounts(t, s, run, second)
}

func checkArchiveOutcomeCounts(t *testing.T, s port.ArchiveRunPersistence, run model.ArchiveRunState, second model.ArchiveExecution) {
	t.Helper()
	ctx := t.Context()
	runs := s.ArchiveRuns()
	other := run
	other.RunID, other.Occurrence, other.NextUnit, other.UnitCount, other.Selected = second.ID, "", 1, 0, false
	storekit.Must(t, runs.CreateRun(ctx, other))
	for _, entry := range []struct {
		runID, ordinal int64
		outcome        model.ArchiveUnitState
	}{
		{run.RunID, 3, model.ArchiveUnitDryRun},
		{run.RunID, 4, model.ArchiveUnitFailed},
		{run.RunID, 5, model.ArchiveUnitSkipped},
		{other.RunID, 1, model.ArchiveUnitFailed},
	} {
		unit := model.ArchiveRunUnit{
			RunID: entry.runID, Ordinal: entry.ordinal, State: model.ArchiveUnitPending,
			Candidate: model.ArchiveCandidate{Items: []model.ArchiveCandidateItem{{ID: 20}, {ID: 21}}},
		}
		storekit.Must(t, runs.CreateUnit(ctx, unit))
		unit.State = entry.outcome
		storekit.Must(t, runs.SettleUnit(ctx, unit))
	}
	processed, failed, err := runs.CountUnitOutcomes(ctx, run.RunID)
	storekit.Must(t, err)
	storekit.Same(t, "archived and dry-run units count once", int64(2), processed)
	storekit.Same(t, "only this run's failed units count", int64(1), failed)
	processed, failed, err = runs.CountUnitOutcomes(ctx, -1)
	storekit.Must(t, err)
	storekit.Same(t, "no matching rows yield zero processed", int64(0), processed)
	storekit.Same(t, "no matching rows yield zero failures", int64(0), failed)
}

func testArchiveScheduleOwner(t *testing.T, s port.ArchiveRunPersistence) {
	t.Helper()
	ctx := t.Context()
	runs := s.ArchiveRuns()
	const key = "same-policy-key"
	legacy, smart := model.ArchiveRetentionV1, model.ArchiveSmartV2
	first := model.ArchiveScheduleOwner{
		Revision: "schedule-1", PolicyGeneration: "legacy",
		Caller: kernel.CredentialReference{Name: "editor", TokenID: "reference"},
	}
	second := first
	second.Revision, second.PolicyGeneration, second.ProjectIncarnation = "schedule-2", "smart", "project-incarnation"

	storekit.WantErr(t, runs.PutScheduleOwner(ctx, legacy, key, first), kernel.ErrNotFound)
	storekit.Must(t, s.Archive().CreatePolicy(ctx, fxPolicy(key, legacy)))
	storekit.Must(t, s.Archive().CreatePolicy(ctx, fxPolicy(key, smart)))
	storekit.Must(t, runs.PutScheduleOwner(ctx, legacy, key, first))
	storekit.Must(t, runs.PutScheduleOwner(ctx, smart, key, second))
	first.Revision = "edited-schedule"
	storekit.Must(t, runs.PutScheduleOwner(ctx, legacy, key, first))
	storekit.Same(t, "updated schedule owner", first,
		storekit.Get[model.ArchiveScheduleOwner](t)(runs.ScheduleOwner(ctx, legacy, key)))
	storekit.Must(t, s.Archive().DeletePolicy(ctx, legacy, key))
	_, err := runs.ScheduleOwner(ctx, legacy, key)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	storekit.Same(t, "other family owner", second,
		storekit.Get[model.ArchiveScheduleOwner](t)(runs.ScheduleOwner(ctx, smart, key)))
	storekit.Must(t, runs.DeleteScheduleOwner(ctx, smart, key))
	storekit.Must(t, runs.DeleteScheduleOwner(ctx, smart, key))
	_, err = runs.ScheduleOwner(ctx, smart, key)
	storekit.WantErr(t, err, kernel.ErrNotFound)
}
