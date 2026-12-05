package sql_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	retsql "github.com/weaveplatform/artifactweave/internal/retention/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

func archiveRunRecords(t *testing.T, s *retsql.Store) (model.ArchiveRunState, model.ArchiveRunUnit, model.ArchiveScheduleOwner) {
	t.Helper()
	ctx := t.Context()
	policy := model.ArchivePolicy{Family: model.ArchiveSmartV2, Key: "report", Generation: "original"}
	storekit.Must(t, s.Archive().CreatePolicy(ctx, policy))
	execution := storekit.Get[model.ArchiveExecution](t)(s.Archive().CreateExecution(ctx, model.ArchiveExecution{
		Kind: model.ExecutionArchive, PolicyFamily: policy.Family, PolicyKey: policy.Key,
	}))
	caller := kernel.CredentialReference{Name: "owner", Password: true}
	run := model.ArchiveRunState{
		RunID: execution.ID, Occurrence: "report-occurrence", NextUnit: 1,
		Snapshot: model.ArchiveRunSnapshot{Policy: policy, Caller: caller, SelectedAt: storekit.At(1)},
	}
	unit := model.ArchiveRunUnit{
		RunID: run.RunID, Ordinal: 1, State: model.ArchiveUnitPending,
		Candidate: model.ArchiveCandidate{Items: []model.ArchiveCandidateItem{{ID: 11, Repository: "libs", Path: "artifact.bin"}}},
	}
	owner := model.ArchiveScheduleOwner{Revision: "schedule", PolicyGeneration: policy.Generation, Caller: caller}
	return run, unit, owner
}

func TestAccArchiveRunRejectsUnencodableState(t *testing.T) {
	sqltest.RunModule(t, []dialect.Module{retsql.Module}, retsql.New, func(t *testing.T, open func(*testing.T) *retsql.Store) {
		s := open(t)
		ctx := t.Context()
		runs := s.ArchiveRuns()
		run, unit, owner := archiveRunRecords(t, s)
		outOfRange := time.Date(10000, time.January, 1, 0, 0, 0, 0, time.UTC)

		badRun := run
		badRun.Snapshot.SelectedAt = outOfRange
		wantEncodingFailure(t, runs.CreateRun(ctx, badRun))
		_, err := runs.RunForOccurrence(ctx, run.Occurrence)
		storekit.WantErr(t, err, kernel.ErrNotFound)
		storekit.Must(t, runs.CreateRun(ctx, run))

		badUnit := unit
		badUnit.Candidate.Items = []model.ArchiveCandidateItem{{ID: 11, Updated: outOfRange}}
		wantEncodingFailure(t, runs.CreateUnit(ctx, badUnit))
		storekit.Must(t, runs.CreateUnit(ctx, unit))
		storekit.Same(t, "unencodable candidate did not occupy ordinal", unit,
			storekit.Get[model.ArchiveRunUnit](t)(runs.Unit(ctx, run.RunID, unit.Ordinal)))

		policy := run.Snapshot.Policy
		storekit.Must(t, runs.PutScheduleOwner(ctx, policy.Family, policy.Key, owner))
		badOwner := owner
		badOwner.Caller.Registry = &kernel.RegistryReference{Expires: outOfRange}
		wantEncodingFailure(t, runs.PutScheduleOwner(ctx, policy.Family, policy.Key, badOwner))
		storekit.Same(t, "unencodable owner did not replace saved credential", owner,
			storekit.Get[model.ArchiveScheduleOwner](t)(runs.ScheduleOwner(ctx, policy.Family, policy.Key)))
	}, sqltest.WithPostgres())
}

func wantEncodingFailure(t *testing.T, err error) {
	t.Helper()
	var encodingFailure *json.MarshalerError
	if !errors.As(err, &encodingFailure) {
		t.Fatalf("expected an encoding error, got %v", err)
	}
}

func TestAccArchiveRunCorruptionDoesNotReturnPartialReport(t *testing.T) {
	sqltest.RunModule(t, []dialect.Module{retsql.Module}, retsql.New, func(t *testing.T, open func(*testing.T) *retsql.Store) {
		s := open(t)
		ctx := t.Context()
		runs := s.ArchiveRuns()
		run, unit, owner := archiveRunRecords(t, s)
		policy := run.Snapshot.Policy
		storekit.Must(t, runs.CreateRun(ctx, run))
		storekit.Must(t, runs.CreateUnit(ctx, unit))
		second := unit
		second.Ordinal++
		storekit.Must(t, runs.CreateUnit(ctx, second))
		storekit.Must(t, runs.PutScheduleOwner(ctx, policy.Family, policy.Key, owner))

		rollback := errors.New("roll back injected corruption")
		err := s.Tx(ctx, func(ctx context.Context) error {
			for _, stmt := range []string{
				"UPDATE archive_run_state SET snapshot = '{'",
				"UPDATE archive_run_units SET candidate = '{' WHERE ordinal = 2",
				"UPDATE archive_schedule_owners SET owner = '{'",
			} {
				if err := s.ExecOne(ctx, "inject malformed archive document", stmt); err != nil {
					return fmt.Errorf("prepare corrupt archive rows: %w", err)
				}
			}
			_, err := runs.Run(ctx, run.RunID)
			storekit.WantErr(t, err, kernel.ErrStore)
			_, err = runs.ScheduleOwner(ctx, policy.Family, policy.Key)
			storekit.WantErr(t, err, kernel.ErrStore)
			_, err = runs.Unit(ctx, run.RunID, second.Ordinal)
			storekit.WantErr(t, err, kernel.ErrStore)
			rows, next, err := runs.Units(ctx, run.RunID, kernel.Page{})
			storekit.WantErr(t, err, kernel.ErrStore)
			storekit.Same(t, "healthy prefix is not returned as a complete report", 0, len(rows))
			storekit.Same(t, "failed report does not advance", "", next)
			return rollback
		})
		storekit.WantErr(t, err, rollback)
		rows := storekit.Pages(t, 1, func(p kernel.Page) ([]model.ArchiveRunUnit, string, error) {
			return runs.Units(ctx, run.RunID, p)
		})
		storekit.Same(t, "repaired report resumes at its first unit", []model.ArchiveRunUnit{unit, second}, rows)
	}, sqltest.WithPostgres())
}

func TestAccArchiveRunSettlementReportsStoreFailure(t *testing.T) {
	s := retsql.New(sqltest.OpenSQLite(t, retsql.Module))
	run, unit, _ := archiveRunRecords(t, s)
	storekit.Must(t, s.ArchiveRuns().CreateRun(t.Context(), run))
	storekit.Must(t, s.ArchiveRuns().CreateUnit(t.Context(), unit))
	storekit.Must(t, s.Close())

	unit.State = model.ArchiveUnitMoved
	storekit.WantErr(t, s.ArchiveRuns().SettleUnit(t.Context(), unit), kernel.ErrStore)
}
