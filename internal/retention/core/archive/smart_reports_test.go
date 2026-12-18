package archive_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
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
		run.State, run.Total, run.Completed, run.SuccessBytes = model.ExecutionComplete, 3, 2, 42
		storekit.Must(t, f.store.Archive().UpdateExecution(ctx, run))
		state := storekit.Get[model.ArchiveRunState](t)(f.store.ArchiveRuns().Run(ctx, run.ID))
		for _, ordinal := range []int64{1, 2} {
			unit := model.ArchiveRunUnit{
				RunID: run.ID, Ordinal: ordinal, State: model.ArchiveUnitPending,
				Candidate: model.ArchiveCandidate{Items: []model.ArchiveCandidateItem{{ID: ordinal}}},
			}
			storekit.Must(t, f.store.ArchiveRuns().CreateUnit(ctx, unit))
		}
		storekit.Must(t, f.store.ArchiveRuns().SettleUnit(ctx, model.ArchiveRunUnit{
			RunID: run.ID, Ordinal: 1, State: model.ArchiveUnitDryRun,
		}))
		state.Selected, state.UnitCount, state.Reason = true, 2, model.ArchiveStopped
		return f.store.ArchiveRuns().UpdateRun(ctx, state)
	}))
	f.runs.Authorize = func(context.Context, *kernel.CredentialReference) (archive.RunAuthority, error) {
		return testArchiveAuthority{policyAuthority: "alpha"}, nil
	}
	summary := storekit.Get[archive.SmartRunSummary](t)(f.runs.SmartSummary(ctx, admitted.ID))
	storekit.Same(t, "version selection and outcomes", &archive.SmartRunCounts{Total: 2, Processed: 1}, summary.Counts)
	storekit.Same(t, "unchanged internal file count", int64(2), summary.Run.Completed)
	storekit.Same(t, "unchanged logical bytes", int64(42), summary.Run.SuccessBytes)

	broken := f.runs
	broken.Store = archiveBoundaryStore{f.store, "report_counts"}
	_, err := broken.SmartSummary(ctx, admitted.ID)
	storekit.WantErr(t, err, kernel.ErrStore)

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
	_, err = f.runs.SmartOutcomes(ctx, p.Key, admitted.ID, next)
	storekit.WantErr(t, err, kernel.ErrForbidden)
	_, err = f.runs.SmartSummary(ctx, admitted.ID)
	storekit.WantErr(t, err, kernel.ErrForbidden)
}

func TestUnitSmartArchiveSummaryKeepsHistoricalLogicalBytes(t *testing.T) {
	t.Parallel()
	f := newArchiveWorkerFixture(t)
	ctx := t.Context()
	history := storekit.Get[model.ArchiveExecution](t)(f.store.Archive().CreateExecution(ctx, model.ArchiveExecution{
		PolicyFamily: model.ArchiveSmartV2, PolicyKey: "historic-smart-policy",
		Kind: model.ExecutionArchive, State: model.ExecutionComplete, Total: 2, Completed: 2, SuccessBytes: 42,
	}))

	summary := storekit.Get[archive.SmartRunSummary](t)(f.runs.SmartSummary(ctx, history.ID))
	storekit.Same(t, "historical execution is preserved", history, summary.Run)
	if summary.Counts != nil || summary.Policy != nil {
		t.Fatalf("historical execution has no version counts or policy snapshot: %+v", summary)
	}
}

// TestUnitSmartSummaryReportsPackageRestores reads a Smart package restore by
// the runSummaryId its admission answered, in packages, under the scope it
// was admitted in.
func TestUnitSmartSummaryReportsPackageRestores(t *testing.T) {
	t.Parallel()
	f := newArchiveWorkerFixture(t)
	ctx := t.Context()
	f.runs.Restores = f.store.ArchiveRestore()
	lifetime := "life-1"
	f.runs.ProjectIncarnation = func(context.Context, string) (string, error) { return lifetime, nil }
	create := func(project string, state model.ExecutionState) model.ArchiveExecution {
		t.Helper()
		return storekit.Get[model.ArchiveExecution](t)(f.store.Archive().CreateExecution(ctx, model.ArchiveExecution{
			Kind: model.ExecutionRestore, PolicyFamily: model.ArchiveSmartV2, ProjectKey: project, State: state,
			TriggeredBy: "lead", Destination: []byte(`{"configuration":"new","scope_incarnation":"life-1"}`),
		}))
	}
	run := create("alpha", model.ExecutionCompleteWithErrors)
	file := func(id int64) artifactsapi.ArchiveRestoreFile {
		return artifactsapi.ArchiveRestoreFile{ID: id, Size: 1, SHA: strings.Repeat("b", 64), Path: fmt.Sprintf("libs/%d.jar", id)}
	}
	destinations := []artifactsapi.ArchiveRestoreDestination{{Repository: "libs", Incarnation: "r1", Rule: "new"}}
	storekit.Must(t, f.store.Tx(ctx, func(ctx context.Context) error {
		jobs := f.store.ArchiveRestore()
		storekit.Must(t, jobs.Create(ctx, model.ArchiveRestoreJob{
			ExecutionID: run.ID, Credential: kernel.CredentialReference{Name: "lead", Password: true},
			Units: []artifactsapi.ArchiveRestoreUnit{
				{WholeVersion: true, Files: []artifactsapi.ArchiveRestoreFile{file(1), file(2)}, Destinations: destinations},
				{WholeVersion: true, Files: []artifactsapi.ArchiveRestoreFile{file(3)}, Destinations: destinations},
				{WholeVersion: true, Files: []artifactsapi.ArchiveRestoreFile{file(4)}, Destinations: destinations},
			},
		}))
		storekit.Must(t, jobs.Advance(ctx, run.ID, 0))
		storekit.Must(t, jobs.Advance(ctx, run.ID, 1))
		return jobs.Fail(ctx, run.ID, model.ArchiveRestoreFailure{Unit: 1, Reason: "occupied"})
	}))
	f.runs.Authorize = func(context.Context, *kernel.CredentialReference) (archive.RunAuthority, error) {
		return testArchiveAuthority{policyAuthority: "alpha"}, nil
	}
	summary := storekit.Get[archive.SmartRunSummary](t)(f.runs.SmartSummary(ctx, run.ID))
	storekit.Same(t, "generated policy name", fmt.Sprintf("retention_restore_package_%d", run.ID), summary.Run.PolicyKey)
	storekit.Same(t, "package counts", &archive.SmartRunCounts{Total: 3, Processed: 1, Failed: 1}, summary.Counts)
	if summary.Policy != nil {
		t.Fatalf("a restore has no policy snapshot: %+v", summary.Policy)
	}
	_, err := f.runs.SmartOutcomes(ctx, summary.Run.PolicyKey, run.ID, kernel.Page{})
	storekit.WantErr(t, err, kernel.ErrNotFound)

	refused := create("alpha", model.ExecutionFailed)
	failed := storekit.Get[archive.SmartRunSummary](t)(f.runs.SmartSummary(ctx, refused.ID))
	storekit.Same(t, "an over-limit restore has no plan", &archive.SmartRunCounts{}, failed.Counts)

	other := create("beta", model.ExecutionComplete)
	_, err = f.runs.SmartSummary(ctx, other.ID)
	storekit.WantErr(t, err, kernel.ErrForbidden)
	lifetime = "life-2"
	_, err = f.runs.SmartSummary(ctx, run.ID)
	storekit.WantErr(t, err, kernel.ErrForbidden)
	f.runs.Authorize = func(context.Context, *kernel.CredentialReference) (archive.RunAuthority, error) {
		return testArchiveAuthority{policyAuthority: "platform"}, nil
	}
	_ = storekit.Get[archive.SmartRunSummary](t)(f.runs.SmartSummary(ctx, run.ID))
	legacy := storekit.Get[model.ArchiveExecution](t)(f.store.Archive().CreateExecution(ctx, model.ArchiveExecution{
		Kind: model.ExecutionRestore, PolicyFamily: model.ArchiveRetentionV1, State: model.ExecutionComplete,
	}))
	_, err = f.runs.SmartSummary(ctx, legacy.ID)
	storekit.WantErr(t, err, kernel.ErrNotFound)
}
