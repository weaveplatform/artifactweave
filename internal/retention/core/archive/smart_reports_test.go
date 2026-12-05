package archive_test

import (
	"context"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/retention/core/archive"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

func TestUnitSmartArchiveReportAuthorizesEachOutcomePage(t *testing.T) {
	t.Parallel()
	f := newArchiveWorkerFixture(t)
	ctx := t.Context()
	p := f.policy
	p.Family, p.ProjectKey = model.ArchiveSmartV2, "alpha"
	currentIncarnation := "original-incarnation"
	f.runs.ProjectIncarnation = func(context.Context, string) (string, error) { return currentIncarnation, nil }
	storekit.Must(t, f.store.Archive().CreatePolicy(ctx, p))
	admitted := storekit.Get[archive.RunDetails](t)(f.runs.ManualRun(ctx, p.Family, p.Key, true))
	storekit.Must(t, f.store.Tx(ctx, func(ctx context.Context) error {
		run := admitted.ArchiveExecution
		run.State, run.Total = model.ExecutionComplete, 2
		storekit.Must(t, f.store.Archive().UpdateExecution(ctx, run))
		state := storekit.Get[model.ArchiveRunState](t)(f.store.ArchiveRuns().Run(ctx, run.ID))
		for _, ordinal := range []int64{1, 2} {
			unit := model.ArchiveRunUnit{
				RunID: run.ID, Ordinal: ordinal, State: model.ArchiveUnitPending,
				Candidate: model.ArchiveCandidate{Items: []model.ArchiveCandidateItem{{ID: ordinal}}},
			}
			storekit.Must(t, f.store.ArchiveRuns().CreateUnit(ctx, unit))
		}
		state.Selected, state.UnitCount, state.Reason = true, 2, model.ArchiveStopped
		return f.store.ArchiveRuns().UpdateRun(ctx, state)
	}))
	f.runs.Authorize = func(context.Context, *kernel.CredentialReference) (archive.RunAuthority, error) {
		return testArchiveAuthority{policyAuthority: "alpha"}, nil
	}
	first := storekit.Get[archive.SmartReportPage](t)(f.runs.SmartOutcomes(ctx, p.Key, admitted.ID, kernel.Page{Limit: 1}))
	if len(first.Units) != 1 || first.Units[0].Ordinal != 1 || first.Next == "" {
		t.Fatalf("first report page: %+v", first)
	}
	next := kernel.Page{Limit: 1, After: first.Next}
	for _, fault := range []string{"report_units", "stalled_report"} {
		late := f.runs
		late.Store = archiveBoundaryStore{f.store, fault}
		_, err := late.SmartOutcomes(ctx, p.Key, admitted.ID, next)
		storekit.WantErr(t, err, kernel.ErrStore)
	}

	currentIncarnation = "recreated-incarnation"
	_, err := f.runs.SmartOutcomes(ctx, p.Key, admitted.ID, next)
	storekit.WantErr(t, err, kernel.ErrForbidden)
}
