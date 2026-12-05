package archive_test

import (
	"context"
	"testing"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/retention/core/archive"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/port"
)

type archiveStateFault struct {
	port.ArchiveRunPersistence
	fail string
}

func (s archiveStateFault) ArchiveRuns() port.ArchiveRunsStore {
	return archiveCursorFault{s.ArchiveRunPersistence.ArchiveRuns(), s.fail}
}

type archiveCursorFault struct {
	port.ArchiveRunsStore
	fail string
}

func (s archiveCursorFault) CreateRun(ctx context.Context, r model.ArchiveRunState) error {
	if s.fail == "admit" {
		return kernel.ErrStore
	}
	return s.ArchiveRunsStore.CreateRun(ctx, r) //nolint:wrapcheck // forward the real store behavior
}

func (s archiveCursorFault) CreateUnit(ctx context.Context, u model.ArchiveRunUnit) error {
	if s.fail == "select" {
		return kernel.ErrStore
	}
	return s.ArchiveRunsStore.CreateUnit(ctx, u) //nolint:wrapcheck // forward the real store behavior
}

func (s archiveCursorFault) SettleUnit(ctx context.Context, u model.ArchiveRunUnit) error {
	if s.fail == "settle" {
		return kernel.ErrStore
	}
	return s.ArchiveRunsStore.SettleUnit(ctx, u) //nolint:wrapcheck // forward the real store behavior
}

func (s archiveCursorFault) UpdateRun(ctx context.Context, r model.ArchiveRunState) error {
	if s.fail == "terminal" && r.Reason != "" || s.fail == "cursor" && r.NextUnit == 2 {
		return kernel.ErrStore
	}
	return s.ArchiveRunsStore.UpdateRun(ctx, r) //nolint:wrapcheck // forward the real store behavior
}

func TestUnitArchiveExecutionStoreFaultsKeepDurableWorkRecoverable(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"admit", "select", "settle", "cursor", "terminal"} {
		t.Run(fault, func(t *testing.T) {
			f := newArchiveWorkerFixture(t)
			ctx := t.Context()
			if fault == "admit" {
				f.runs.Store = archiveStateFault{f.store, fault}
				_, err := f.runs.ManualRun(ctx, f.policy.Family, f.policy.Key, false)
				storekit.WantErr(t, err, kernel.ErrStore)
				f.runs.Store = f.store
				_ = f.admitFixture(t)
				return
			}
			run := f.admitFixture(t)
			f.runs.Store = archiveStateFault{f.store, fault}
			worker := f.lease(t, run.ID, "lease")
			f.runs.Move = func(ctx context.Context, req artifactsapi.ArchiveRequest, _ bool, checks artifactsapi.ArchiveChecks) (artifactsapi.ArchiveResult, error) {
				if req.Item.ID == 2 {
					return artifactsapi.ArchiveResult{}, artifactsapi.ErrColdTierUnavailable
				}
				return f.commitMove(ctx, req, checks, 7)
			}
			if fault == "terminal" {
				storekit.Must(t, f.runs.Stop(ctx, run.PolicyFamily, run.ID))
				storekit.WantErr(t, f.runs.Execute(ctx, worker), work.ErrUnsettled)
			} else {
				storekit.WantErr(t, f.runs.Execute(ctx, worker), kernel.ErrStore)
			}
			got := storekit.Get[archive.RunDetails](t)(f.runs.Get(ctx, run.PolicyFamily, run.ID))
			if !got.State.Active() || got.Completed != 0 || f.countMoves(t, 1) != 0 {
				t.Fatalf("fault committed a partial publication: %+v", got)
			}
			f.runs.Store = f.store
			storekit.Must(t, f.runs.Execute(ctx, worker))
			got = storekit.Get[archive.RunDetails](t)(f.runs.Get(ctx, run.PolicyFamily, run.ID))
			if got.State.Active() {
				t.Fatalf("archive did not recover after store fault: %+v", got)
			}
			storekit.Must(t, f.runs.Execute(ctx, worker))
		})
	}
}

func TestUnitArchiveExecutionClassifiesSkippedAndInvalidWork(t *testing.T) {
	t.Parallel()
	t.Run("duplicate_cold_copy_preserves_counts", func(t *testing.T) {
		f := newArchiveWorkerFixture(t)
		ctx := t.Context()
		run := f.admitFixture(t)
		f.runs.Move = func(context.Context, artifactsapi.ArchiveRequest, bool, artifactsapi.ArchiveChecks) (artifactsapi.ArchiveResult, error) {
			return artifactsapi.ArchiveResult{Skipped: true}, nil
		}
		storekit.Must(t, f.runs.Execute(ctx, f.lease(t, run.ID, "worker")))
		got := storekit.Get[archive.RunDetails](t)(f.runs.Get(ctx, run.PolicyFamily, run.ID))
		first := storekit.Get[model.ArchiveRunUnit](t)(f.store.ArchiveRuns().Unit(ctx, run.ID, 1))
		if got.State != model.ExecutionComplete || got.Completed != 0 || got.Failed != 0 || first.State != model.ArchiveUnitSkipped {
			t.Fatalf("duplicate cold content altered publication totals: %+v, %+v", got, first)
		}
	})
	t.Run("unready_or_invalid", func(t *testing.T) {
		f := newArchiveWorkerFixture(t)
		ctx := t.Context()
		f.policy.Criteria = nil
		storekit.Must(t, f.store.Archive().UpdatePolicy(ctx, f.policy))
		run := f.admitFixture(t)
		_, err := f.runs.Step(ctx, run.ID, nil)
		storekit.WantErr(t, err, kernel.ErrStore)
		fence := func(context.Context) error { return nil }
		err = f.store.Tx(ctx, func(ctx context.Context) error {
			_, err := f.runs.Step(ctx, run.ID, fence)
			return err
		})
		storekit.WantErr(t, err, kernel.ErrInvalid)
		storekit.WantErr(t, f.runs.Execute(ctx, work.WorkItem{Kind: archive.WorkKind, Key: "invalid"}), work.ErrPermanent)
		worker := f.lease(t, run.ID, "worker")
		storekit.Must(t, f.runs.Execute(ctx, worker))
		got := storekit.Get[archive.RunDetails](t)(f.runs.Get(ctx, run.PolicyFamily, run.ID))
		if got.State != model.ExecutionFailed || got.Reason != model.ArchiveExecutionError {
			t.Fatalf("corrupt archived policy was left active: %+v", got)
		}
	})
}

func TestUnitArchiveDiscoveryExcludesUnreadableItems(t *testing.T) {
	t.Parallel()
	f := newArchiveWorkerFixture(t)
	ctx := t.Context()
	f.runs.Authorize = func(context.Context, *kernel.CredentialReference) (archive.RunAuthority, error) {
		return testArchiveAuthority{policyAuthority: "platform", hiddenPath: "file-2"}, nil
	}
	run := f.admitFixture(t)
	f.runs.Move = func(ctx context.Context, req artifactsapi.ArchiveRequest, _ bool, checks artifactsapi.ArchiveChecks) (artifactsapi.ArchiveResult, error) {
		return f.commitMove(ctx, req, checks, 7)
	}
	storekit.Must(t, f.runs.Execute(ctx, f.lease(t, run.ID, "worker")))
	got := storekit.Get[archive.RunDetails](t)(f.runs.Get(ctx, run.PolicyFamily, run.ID))
	if got.State != model.ExecutionComplete || got.Total != 1 || got.Completed != 1 || got.SuccessBytes != 7 {
		t.Fatalf("unreadable content leaked into archive selection: %+v", got)
	}
	_, err := f.store.ArchiveRuns().Unit(ctx, got.ID, 2)
	storekit.WantErr(t, err, kernel.ErrNotFound)
}

func TestUnitArchiveReadAndAdmissionFailClosedWhenGuardUnavailable(t *testing.T) {
	t.Parallel()
	f := newArchiveWorkerFixture(t)
	ctx := t.Context()
	run := f.admitFixture(t)
	runs := f.runs
	runs.Guard = func(context.Context) error { return kernel.ErrStore }
	_, err := runs.Get(ctx, run.PolicyFamily, run.ID)
	storekit.WantErr(t, err, kernel.ErrStore)
	_, err = runs.ManualRun(ctx, run.PolicyFamily, run.PolicyKey, false)
	storekit.WantErr(t, err, kernel.ErrStore)
	runs.Guard = nil
	storekit.WantErr(t, runs.Stop(ctx, run.PolicyFamily, run.ID), kernel.ErrStore)
	runs = f.runs
	runs.Authorize = nil
	_, _, err = runs.Units(ctx, run.PolicyFamily, run.PolicyKey, run.ID, kernel.Page{})
	storekit.WantErr(t, err, kernel.ErrStore)
}

func TestUnitArchiveHistoricRowsWithoutSnapshotStayPlatformOnly(t *testing.T) {
	t.Parallel()
	f := newArchiveWorkerFixture(t)
	ctx := t.Context()
	historic := storekit.Get[model.ArchiveExecution](t)(f.store.Archive().CreateExecution(ctx, model.ArchiveExecution{
		PolicyFamily: model.ArchiveSmartV2, ProjectKey: "alpha", PolicyKey: "old-policy",
		Kind: model.ExecutionArchive, State: model.ExecutionComplete,
	}))
	status := storekit.Get[archive.RunDetails](t)(f.runs.Get(ctx, historic.PolicyFamily, historic.ID))
	storekit.Same(t, "historic execution", historic, status.ArchiveExecution)
	_, err := f.runs.Get(ctx, historic.PolicyFamily, historic.ID+1)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	_, err = f.runs.Get(ctx, "invalid-family", historic.ID)
	storekit.WantErr(t, err, kernel.ErrInvalid)
	f.runs.Authorize = func(context.Context, *kernel.CredentialReference) (archive.RunAuthority, error) {
		return testArchiveAuthority{policyAuthority: "alpha"}, nil
	}
	_, _, err = f.runs.Units(ctx, historic.PolicyFamily, historic.PolicyKey, historic.ID, kernel.Page{})
	storekit.WantErr(t, err, kernel.ErrNotFound)
	f.runs.Authorize = func(context.Context, *kernel.CredentialReference) (archive.RunAuthority, error) {
		return testArchiveAuthority{}, nil
	}
	_, err = f.runs.Get(ctx, historic.PolicyFamily, historic.ID)
	storekit.WantErr(t, err, kernel.ErrForbidden)
}

func TestUnitArchiveFinalAttemptKeepsUnsettledTerminalWorkRetryable(t *testing.T) {
	t.Parallel()
	f := newArchiveWorkerFixture(t)
	ctx := t.Context()
	run := f.admitFixture(t)
	f.runs.Selection.Items = func(context.Context, artifactsapi.ArchiveItemQuery) ([]artifactsapi.ArchiveItem, error) {
		return nil, kernel.ErrStore
	}
	f.runs.Store = archiveStateFault{f.store, "terminal"}
	worker := f.lease(t, run.ID, "worker")
	worker.FinalAttempt = true
	storekit.WantErr(t, f.runs.Execute(ctx, worker), work.ErrUnsettled)
	stillActive := storekit.Get[archive.RunDetails](t)(f.runs.Get(ctx, run.PolicyFamily, run.ID))
	if !stillActive.State.Active() {
		t.Fatalf("unable to persist termination, but execution already ended: %+v", stillActive)
	}
	f.runs.Store = f.store
	storekit.Must(t, f.runs.Execute(ctx, worker))
	done := storekit.Get[archive.RunDetails](t)(f.runs.Get(ctx, run.PolicyFamily, run.ID))
	if done.State != model.ExecutionFailed || done.Reason != model.ArchiveExecutionError {
		t.Fatalf("retried failure did not publish its terminal state: %+v", done)
	}
}

func TestUnitArchiveRejectsMoverCountersThatDisagreeWithPublishedUnit(t *testing.T) {
	t.Parallel()
	f := newArchiveWorkerFixture(t)
	ctx := t.Context()
	run := f.admitFixture(t)
	f.runs.Move = func(ctx context.Context, req artifactsapi.ArchiveRequest, _ bool, checks artifactsapi.ArchiveChecks) (artifactsapi.ArchiveResult, error) {
		return f.commitMove(ctx, req, checks, 9)
	}
	worker := f.lease(t, run.ID, "worker")
	storekit.WantErr(t, f.runs.Execute(ctx, worker), kernel.ErrStore)
	got := storekit.Get[archive.RunDetails](t)(f.runs.Get(ctx, run.PolicyFamily, run.ID))
	if got.Completed != 0 || got.SuccessBytes != 0 || f.countMoves(t, 1) != 0 {
		t.Fatalf("incorrect mover counters committed the move or progress: %+v", got)
	}
}
