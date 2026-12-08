package restore_test

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/port"
	"github.com/weaveplatform/artifactweave/internal/retention/core/restore"
)

var errRestoreStatusWrite = errors.New("restore metadata write outcome unavailable")

type restoreStatusFault struct {
	port.ArchiveStore
	fail func(model.ArchiveExecution) bool
}

func (s restoreStatusFault) UpdateExecution(ctx context.Context, e model.ArchiveExecution) error {
	if err := s.ArchiveStore.UpdateExecution(ctx, e); err != nil {
		return err
	}
	if s.fail(e) {
		return errRestoreStatusWrite
	}
	return nil
}

type restoreJobOverride struct {
	restore.Store
	jobs port.ArchiveRestoreStore
}

func (s restoreJobOverride) ArchiveRestore() port.ArchiveRestoreStore { return s.jobs }

type restorePlanWriteFault struct{ port.ArchiveRestoreStore }

func (s restorePlanWriteFault) Create(ctx context.Context, job model.ArchiveRestoreJob) error {
	if err := s.ArchiveRestoreStore.Create(ctx, job); err != nil {
		return err
	}
	return errRestoreStatusWrite
}

type restorePlanReadFault struct {
	port.ArchiveRestoreStore
	missing bool
}

func (s restorePlanReadFault) Job(ctx context.Context, id int64) (model.ArchiveRestoreJob, error) {
	if s.missing {
		return model.ArchiveRestoreJob{}, kernel.ErrNotFound
	}
	job, err := s.ArchiveRestoreStore.Job(ctx, id)
	job.NextUnit = len(job.Units) + 1
	return job, err
}

func TestUnitRestoreDoesNotExecuteAnUnreadablePlan(t *testing.T) {
	for _, tc := range []struct {
		name    string
		missing bool
		want    error
	}{
		{name: "missing plan", missing: true, want: kernel.ErrNotFound},
		{name: "invalid cursor", want: kernel.ErrInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			f := newRestoreBoundaries()
			run := storekit.Get[model.ArchiveExecution](t)(admitRestoreUnits(f.service, ctx, restoreTestUnit("libs", 1)))
			f.service.Store = restoreJobOverride{Store: f.db, jobs: restorePlanReadFault{ArchiveRestoreStore: f.db.ArchiveRestore(), missing: tc.missing}}
			f.service.Restorer = restoreStub(func(context.Context, artapi.ArchiveRestoreUnit, artapi.ArchiveRestoreChecks) error {
				t.Fatal("invalid restore plan reached publication")
				return nil
			})
			err := f.service.Execute(ctx, f.lease(t, "worker"))
			storekit.WantErr(t, err, tc.want)
			storekit.WantErr(t, err, work.ErrUnsettled)
			job := storekit.Get[model.ArchiveRestoreJob](t)(f.db.ArchiveRestore().Job(ctx, run.ID))
			storekit.Same(t, "cursor remains at start", 0, job.NextUnit)
		})
	}
}

func TestUnitRestoreRollsBackProgressWhenDestinationIsUnreadable(t *testing.T) {
	ctx := t.Context()
	f := newRestoreBoundaries()
	run := storekit.Get[model.ArchiveExecution](t)(admitRestoreUnits(f.service, ctx, restoreTestUnit("libs", 1)))
	bad := run
	bad.Destination = []byte("{")
	storekit.Must(t, f.db.Archive().UpdateExecution(ctx, bad))
	f.service.Restorer = restoreStub(func(ctx context.Context, unit artapi.ArchiveRestoreUnit, checks artapi.ArchiveRestoreChecks) error {
		return f.db.Tx(ctx, func(ctx context.Context) error { return checks.Record(ctx, unit.Destinations[0]) })
	})
	lease := f.lease(t, "worker")
	storekit.WantErr(t, f.service.Execute(ctx, lease), work.ErrUnsettled)
	job := storekit.Get[model.ArchiveRestoreJob](t)(f.db.ArchiveRestore().Job(ctx, run.ID))
	execution := storekit.Get[model.ArchiveExecution](t)(f.db.Archive().Execution(ctx, run.ID))
	storekit.Same(t, "progress transaction rolled back", 0, job.NextUnit)
	storekit.Same(t, "no files reported restored", int64(0), execution.Completed)
	execution.Destination = run.Destination
	storekit.Must(t, f.db.Archive().UpdateExecution(ctx, execution))
	storekit.Must(t, f.service.Execute(ctx, lease))
	execution = storekit.Get[model.ArchiveExecution](t)(f.db.Archive().Execution(ctx, run.ID))
	storekit.Same(t, "retry counted one restore", int64(1), execution.Completed)
}

func TestUnitRestoreAdmissionRefusesBeforePublishingWork(t *testing.T) {
	for _, stage := range []string{"current credential", "plan resolution", "plan persistence"} {
		t.Run(stage, func(t *testing.T) {
			ctx := t.Context()
			f := newRestoreBoundaries()
			s := f.service
			want := errRestoreStatusWrite
			if stage == "current credential" {
				want = kernel.ErrForbidden
				s.Refresh = func(ctx context.Context, _ kernel.CredentialReference, _ model.ArchiveExecution) (context.Context, error) {
					return ctx, kernel.ErrForbidden
				}
			}
			if stage == "plan persistence" {
				s.Store = restoreJobOverride{Store: f.db, jobs: restorePlanWriteFault{f.db.ArchiveRestore()}}
			}
			e, err := s.Admit(ctx, model.ArchiveRetentionV1, "", kernel.CredentialReference{Name: "admin", Password: true},
				func(context.Context) ([]artapi.ArchiveRestoreUnit, restore.Destination, error) {
					switch stage {
					case "current credential":
						t.Fatal("denied caller reached archive selection")
					case "plan resolution":
						return nil, restore.Destination{}, errRestoreStatusWrite
					}
					return []artapi.ArchiveRestoreUnit{restoreTestUnit("libs", 1)}, restore.Destination{}, nil
				})
			storekit.WantErr(t, err, want)
			storekit.Same(t, "failed admission returned no execution", int64(0), e.ID)
			_, err = f.db.Archive().Execution(ctx, 1)
			storekit.WantErr(t, err, kernel.ErrNotFound)
			_, err = f.db.ArchiveRestore().Job(ctx, 1)
			storekit.WantErr(t, err, kernel.ErrNotFound)
			stats := storekit.Get[[]work.WorkStats](t)(f.db.WorkQueue().Stats(ctx))
			storekit.Same(t, "nothing enqueued", 0, len(stats))
		})
	}
}

func TestUnitRestoreRetriesAtLastDurablePositionAfterStatusWriteFailure(t *testing.T) {
	for _, tc := range []struct {
		name         string
		state        model.ExecutionState
		interrupt    bool
		final        bool
		wantPosition int
		wantReads    int
	}{
		{"unit progress", model.ExecutionInProgress, false, false, 0, 2},
		{"transient failure status", model.ExecutionInProgressWithErrors, true, false, 0, 2},
		{"final failure progress", model.ExecutionInProgressWithErrors, true, true, 0, 2},
		{"terminal execution", model.ExecutionComplete, false, false, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			f := newRestoreBoundaries()
			run := storekit.Get[model.ArchiveExecution](t)(admitRestoreUnits(f.service, ctx, restoreTestUnit("libs", 1)))
			readCount, faults := 0, 0
			failure := tc.interrupt
			f.service.Restorer = restoreStub(func(ctx context.Context, unit artapi.ArchiveRestoreUnit, checks artapi.ArchiveRestoreChecks) error {
				readCount++
				if failure {
					return errRestoreInterrupted
				}
				return f.db.Tx(ctx, func(ctx context.Context) error { return checks.Record(ctx, unit.Destinations[0]) })
			})
			f.service.Store = restoreArchiveOverride{Store: f.db, archive: restoreStatusFault{
				ArchiveStore: f.db.Archive(),
				fail: func(e model.ArchiveExecution) bool {
					if e.State != tc.state || (e.State == model.ExecutionInProgress && e.Completed == 0) {
						return false
					}
					faults++
					return faults == 1
				},
			}}
			lease := f.lease(t, "worker")
			lease.FinalAttempt = tc.final
			err := f.service.Execute(ctx, lease)
			storekit.WantErr(t, err, errRestoreStatusWrite)
			storekit.WantErr(t, err, work.ErrUnsettled)
			storekit.Same(t, "exactly one fault injected", 1, faults)
			job := storekit.Get[model.ArchiveRestoreJob](t)(f.db.ArchiveRestore().Job(ctx, run.ID))
			storekit.Same(t, "cursor preserves the last completed unit", tc.wantPosition, job.NextUnit)
			before := storekit.Get[model.ArchiveExecution](t)(f.db.Archive().Execution(ctx, run.ID))
			storekit.Same(t, "failed status write left run active", model.ExecutionInProgress, before.State)
			storekit.Same(t, "uncommitted failures not counted", int64(0), before.Failed)
			storekit.Same(t, "durable completed count", int64(tc.wantPosition), before.Completed)

			failure = false
			now := f.service.Now()
			storekit.Must(t, f.db.WorkQueue().Fail(ctx, lease.Kind, lease.Key, lease.Generation, work.WorkFailure{
				Error: err.Error(), Now: now, RetryAt: now,
			}))
			storekit.Must(t, f.service.Execute(ctx, f.lease(t, "retry-worker")))
			finished := storekit.Get[model.ArchiveExecution](t)(f.db.Archive().Execution(ctx, run.ID))
			storekit.Same(t, "same job became complete", model.ExecutionComplete, finished.State)
			storekit.Same(t, "unit counted once after recovery", int64(1), finished.Completed)
			storekit.Same(t, "non-durable failure cleared", int64(0), finished.Failed)
			storekit.Same(t, "reads resume at last durable position", tc.wantReads, readCount)
		})
	}
}

func TestUnitRestoreWorkerRefusesInvalidJobReferences(t *testing.T) {
	ctx := t.Context()
	f := newRestoreBoundaries()
	storekit.WantErr(t, f.service.Execute(ctx, work.WorkItem{Kind: restore.WorkKind, Key: "01"}), work.ErrPermanent)
	archive := storekit.Get[model.ArchiveExecution](t)(f.db.Archive().CreateExecution(ctx, model.ArchiveExecution{
		Kind: model.ExecutionArchive, State: model.ExecutionPending,
	}))
	storekit.Must(t, f.db.WorkQueue().Enqueue(ctx, restore.WorkKind, strconv.FormatInt(archive.ID, 10), nil, f.service.Now()))
	err := f.service.Execute(ctx, f.lease(t, "worker"))
	storekit.WantErr(t, err, work.ErrUnsettled)
	storekit.WantErr(t, err, kernel.ErrStore)
	storekit.Same(t, "archive execution untouched", archive,
		storekit.Get[model.ArchiveExecution](t)(f.db.Archive().Execution(ctx, archive.ID)))
}

func TestUnitRestoreProgressRejectsCountersBeyondSelectedBytes(t *testing.T) {
	ctx := t.Context()
	f := newRestoreBoundaries()
	run := storekit.Get[model.ArchiveExecution](t)(admitRestoreUnits(f.service, ctx, restoreTestUnit("libs", 1)))
	// Model disagreement between the private plan and public counters after a
	// faulty write. The worker must retain the unit rather than overshoot.
	mismatched := run
	mismatched.TotalBytes = run.TotalBytes - 1
	storekit.Must(t, f.db.Archive().UpdateExecution(ctx, mismatched))
	lease := f.lease(t, "worker")
	f.service.Restorer = restoreStub(func(ctx context.Context, unit artapi.ArchiveRestoreUnit, checks artapi.ArchiveRestoreChecks) error {
		return f.db.Tx(ctx, func(ctx context.Context) error { return checks.Record(ctx, unit.Destinations[0]) })
	})
	err := f.service.Execute(ctx, lease)
	storekit.WantErr(t, err, kernel.ErrStore)
	storekit.WantErr(t, err, work.ErrUnsettled)
	progress := storekit.Get[model.ArchiveRestoreJob](t)(f.db.ArchiveRestore().Job(ctx, run.ID))
	storekit.Same(t, "inconsistent report did not commit progress", 0, progress.NextUnit)
	state := storekit.Get[model.ArchiveExecution](t)(f.db.Archive().Execution(ctx, run.ID))
	storekit.Same(t, "inconsistent report did not overcount", int64(0), state.SuccessBytes)
	state.TotalBytes = run.TotalBytes
	storekit.Must(t, f.db.Archive().UpdateExecution(ctx, state))
	storekit.Must(t, f.service.Execute(ctx, lease))
	state = storekit.Get[model.ArchiveExecution](t)(f.db.Archive().Execution(ctx, run.ID))
	storekit.Same(t, "corrected report completed", model.ExecutionComplete, state.State)
	storekit.Same(t, "corrected report counted bytes once", run.TotalBytes, state.SuccessBytes)
}

type restoreCursorWriteFault struct{ port.ArchiveRestoreStore }

func (s restoreCursorWriteFault) Advance(ctx context.Context, id int64, next int) error {
	if err := s.ArchiveRestoreStore.Advance(ctx, id, next); err != nil {
		return err
	}
	return errRestoreStatusWrite
}

type restoreExecutionReadFault struct {
	port.ArchiveStore
	fail *bool
}

func (s restoreExecutionReadFault) Execution(ctx context.Context, id int64) (model.ArchiveExecution, error) {
	if *s.fail {
		return model.ArchiveExecution{}, errRestoreStatusWrite
	}
	return s.ArchiveStore.Execution(ctx, id)
}

func TestUnitRestoreRollsBackCursorOnPublicationPersistenceFailure(t *testing.T) {
	for _, stage := range []string{"advance cursor", "read execution after advance"} {
		t.Run(stage, func(t *testing.T) {
			ctx := t.Context()
			f := newRestoreBoundaries()
			run := storekit.Get[model.ArchiveExecution](t)(admitRestoreUnits(f.service, ctx, restoreTestUnit("libs", 1)))
			inPublication := false
			if stage == "advance cursor" {
				f.service.Store = restoreJobOverride{Store: f.db, jobs: restoreCursorWriteFault{f.db.ArchiveRestore()}}
			} else {
				f.service.Store = restoreArchiveOverride{Store: f.db, archive: restoreExecutionReadFault{f.db.Archive(), &inPublication}}
			}
			f.service.Restorer = restoreStub(func(ctx context.Context, unit artapi.ArchiveRestoreUnit, checks artapi.ArchiveRestoreChecks) error {
				inPublication = true
				defer func() { inPublication = false }()
				return f.db.Tx(ctx, func(ctx context.Context) error { return checks.Record(ctx, unit.Destinations[0]) })
			})
			lease := f.lease(t, "worker")
			err := f.service.Execute(ctx, lease)
			storekit.WantErr(t, err, errRestoreStatusWrite)
			storekit.WantErr(t, err, work.ErrUnsettled)
			job := storekit.Get[model.ArchiveRestoreJob](t)(f.db.ArchiveRestore().Job(ctx, run.ID))
			storekit.Same(t, "cursor rolled back", 0, job.NextUnit)
			execution := storekit.Get[model.ArchiveExecution](t)(f.db.Archive().Execution(ctx, run.ID))
			storekit.Same(t, "unit was not counted", int64(0), execution.Completed)
			f.service.Store = f.db
			storekit.Must(t, f.service.Execute(ctx, lease))
			execution = storekit.Get[model.ArchiveExecution](t)(f.db.Archive().Execution(ctx, run.ID))
			storekit.Same(t, "retry counted one unit", int64(1), execution.Completed)
			storekit.Same(t, "retry settled the execution", model.ExecutionComplete, execution.State)
		})
	}
}

// A BEFORE_CREATE worker's refusal of a unit (HOOK-03) settles it as
// failed on the first attempt: a retry would be refused the same way.
func TestUnitRestoreWorkerRefusalFailsTheUnitAtOnce(t *testing.T) {
	ctx := t.Context()
	f := newRestoreBoundaries()
	run := storekit.Get[model.ArchiveExecution](t)(admitRestoreUnits(f.service, ctx, restoreTestUnit("libs", 1)))
	f.service.Restorer = restoreStub(func(context.Context, artapi.ArchiveRestoreUnit, artapi.ArchiveRestoreChecks) error {
		return &artapi.GateRefusal{Action: artapi.ActionBeforeCreate, Worker: "w", Message: "stays archived"}
	})
	storekit.Must(t, f.service.Execute(ctx, f.lease(t, "worker")))
	finished := storekit.Get[model.ArchiveExecution](t)(f.db.Archive().Execution(ctx, run.ID))
	storekit.Same(t, "refused unit counted as failed", int64(1), finished.Failed)
	storekit.Same(t, "nothing completed", int64(0), finished.Completed)
	storekit.Same(t, "the worker's message is the reason", []model.ArchiveRestoreFailure{{Unit: 0, Reason: "stays archived"}},
		storekit.Get[[]model.ArchiveRestoreFailure](t)(f.db.ArchiveRestore().Failures(ctx, run.ID)))
}

// TestUnitRestoreFailedUnitsRecordTheirReason: a BEFORE_CREATE refusal keeps
// the worker's message, bounded to one line, and any other failure on its
// final attempt keeps a code, never the error's text.
func TestUnitRestoreFailedUnitsRecordTheirReason(t *testing.T) {
	ctx := t.Context()
	f := newRestoreBoundaries()
	prefix := "line one line two "
	long := "line one\nline\ttwo " + strings.Repeat("é", model.MaxRestoreFailureReason)
	causes := []error{
		&artapi.GateRefusal{Action: artapi.ActionBeforeCreate, Worker: "w", Message: "libs/a.jar stays archived"},
		nil,
		fmt.Errorf("parent occupied for postgres://admin:s3cret@db: %w", kernel.ErrConflict),
		errors.New("s3 endpoint https://key:s3cret@bucket refused"),
		&artapi.GateRefusal{Action: artapi.ActionBeforeCreate, Worker: "w", Message: " \n "},
		&artapi.GateRefusal{Action: artapi.ActionBeforeCreate, Worker: "w", Message: long},
		fmt.Errorf("cold read: %w", blob.ErrNotFound),
		artapi.ErrColdTierUnavailable,
		fmt.Errorf("destination: %w", kernel.ErrForbidden),
	}
	units := make([]artapi.ArchiveRestoreUnit, 0, len(causes))
	for i := range causes {
		units = append(units, restoreTestUnit("libs", int64(i+1)))
	}
	run := storekit.Get[model.ArchiveExecution](t)(admitRestoreUnits(f.service, ctx, units...))
	f.service.Restorer = restoreStub(func(ctx context.Context, unit artapi.ArchiveRestoreUnit, checks artapi.ArchiveRestoreChecks) error {
		if err := causes[unit.Files[0].ID-1]; err != nil {
			return err
		}
		return f.db.Tx(ctx, func(ctx context.Context) error { return checks.Record(ctx, unit.Destinations[0]) })
	})
	lease := f.lease(t, "final-worker")
	lease.FinalAttempt = true
	storekit.Must(t, f.service.Execute(ctx, lease))
	bounded := prefix + strings.Repeat("é", (model.MaxRestoreFailureReason-len(prefix))/2)
	storekit.Same(t, "each failed unit's reason", []model.ArchiveRestoreFailure{
		{Unit: 0, Reason: "libs/a.jar stays archived"},
		{Unit: 2, Reason: "destination_changed"},
		{Unit: 3, Reason: "restore_failed"},
		{Unit: 4, Reason: "worker_refused"},
		{Unit: 5, Reason: bounded},
		{Unit: 6, Reason: "blob_unavailable"},
		{Unit: 7, Reason: "cold_storage_unavailable"},
		{Unit: 8, Reason: "access_denied"},
	}, storekit.Get[[]model.ArchiveRestoreFailure](t)(f.db.ArchiveRestore().Failures(ctx, run.ID)))
	finished := storekit.Get[model.ArchiveExecution](t)(f.db.Archive().Execution(ctx, run.ID))
	storekit.Same(t, "failed count matches the reasons", int64(8), finished.Failed)
}

// TestUnitRestoreFailuresNameEachUnitsItems: the history's failures name a
// failed unit's archived files from the plan, and a reason beyond the plan
// is a store fault rather than an empty entry.
func TestUnitRestoreFailuresNameEachUnitsItems(t *testing.T) {
	ctx := t.Context()
	f := newRestoreBoundaries()
	version, single := restoreTestUnit("libs", 1, 2), restoreTestUnit("libs", 3)
	version.Files[0].Path, version.Files[1].Path, single.Files[0].Path = "libs/v/1.0/a.jar", "libs/v/1.0/a.pom", "libs/b.bin"
	run := storekit.Get[model.ArchiveExecution](t)(admitRestoreUnits(f.service, ctx, version, single))
	none := storekit.Get[[]restore.FailedUnit](t)(f.service.Failures(ctx, run.ID))
	storekit.Same(t, "no failures yet", 0, len(none))
	f.service.Restorer = restoreStub(func(context.Context, artapi.ArchiveRestoreUnit, artapi.ArchiveRestoreChecks) error {
		return &artapi.GateRefusal{Action: artapi.ActionBeforeCreate, Worker: "w", Message: "no"}
	})
	storekit.Must(t, f.service.Execute(ctx, f.lease(t, "worker")))
	storekit.Same(t, "each failed unit's items and reason", []restore.FailedUnit{
		{Items: []string{"libs/v/1.0/a.jar", "libs/v/1.0/a.pom"}, Reason: "no"},
		{Items: []string{"libs/b.bin"}, Reason: "no"},
	}, storekit.Get[[]restore.FailedUnit](t)(f.service.Failures(ctx, run.ID)))

	short := restoreJobOverride{Store: f.db, jobs: restoreShortPlan{f.db.ArchiveRestore()}}
	f.service.Store = short
	_, err := f.service.Failures(ctx, run.ID)
	storekit.WantErr(t, err, kernel.ErrStore)
	f.service.Store = restoreJobOverride{Store: f.db, jobs: restorePlanReadFault{ArchiveRestoreStore: f.db.ArchiveRestore(), missing: true}}
	_, err = f.service.Failures(ctx, run.ID)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	f.service.Store = restoreJobOverride{Store: f.db, jobs: restoreFailuresFault{f.db.ArchiveRestore()}}
	_, err = f.service.Failures(ctx, run.ID)
	storekit.WantErr(t, err, errRestoreStatusWrite)
}

type restoreShortPlan struct{ port.ArchiveRestoreStore }

func (s restoreShortPlan) Job(ctx context.Context, id int64) (model.ArchiveRestoreJob, error) {
	job, err := s.ArchiveRestoreStore.Job(ctx, id)
	job.Units = job.Units[:1]
	return job, err
}

type restoreFailuresFault struct{ port.ArchiveRestoreStore }

func (restoreFailuresFault) Failures(context.Context, int64) ([]model.ArchiveRestoreFailure, error) {
	return nil, errRestoreStatusWrite
}

// TestUnitRestoreRetriedUnitKeepsNoReason: a failure the queue will retry
// settles nothing, so it records no reason until its final attempt.
func TestUnitRestoreRetriedUnitKeepsNoReason(t *testing.T) {
	ctx := t.Context()
	f := newRestoreBoundaries()
	run := storekit.Get[model.ArchiveExecution](t)(admitRestoreUnits(f.service, ctx, restoreTestUnit("libs", 1)))
	f.service.Restorer = restoreStub(func(context.Context, artapi.ArchiveRestoreUnit, artapi.ArchiveRestoreChecks) error {
		return errRestoreInterrupted
	})
	if err := f.service.Execute(ctx, f.lease(t, "worker")); !errors.Is(err, errRestoreInterrupted) {
		t.Fatalf("retryable failure: %v", err)
	}
	failures := storekit.Get[[]model.ArchiveRestoreFailure](t)(f.db.ArchiveRestore().Failures(ctx, run.ID))
	storekit.Same(t, "no reason before the final attempt", 0, len(failures))
}
