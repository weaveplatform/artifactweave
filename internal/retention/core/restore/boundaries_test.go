package restore_test

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artmodel "github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/restore"
)

type restoreBoundaries struct {
	db      *inmem.Store
	now     atomic.Pointer[time.Time]
	service restore.Service
}

func newRestoreBoundaries() *restoreBoundaries {
	f := &restoreBoundaries{db: inmem.New()}
	at := time.Date(2026, time.November, 12, 0, 0, 0, 0, time.UTC)
	f.now.Store(&at)
	f.service = restore.Service{
		Store: f.db, Now: func() time.Time { return *f.now.Load() },
		Refresh: func(ctx context.Context, _ kernel.CredentialReference, _ model.ArchiveExecution) (context.Context, error) {
			return ctx, nil
		},
	}
	return f
}

func restoreTestUnit(repository string, ids ...int64) artapi.ArchiveRestoreUnit {
	unit := artapi.ArchiveRestoreUnit{
		WholeVersion: len(ids) > 1,
		Destinations: []artapi.ArchiveRestoreDestination{{Repository: repository, Incarnation: "initial", Prefix: "warm"}},
	}
	for _, id := range ids {
		unit.Files = append(unit.Files, artapi.ArchiveRestoreFile{ID: id, SHA: strings.Repeat("a", 64), Size: 3 * id})
	}
	return unit
}

func admitRestoreUnits(s restore.Service, ctx context.Context, units ...artapi.ArchiveRestoreUnit) (model.ArchiveExecution, error) {
	return s.Admit(ctx, model.ArchiveRetentionV1, "", kernel.CredentialReference{Name: "admin", Password: true},
		func(context.Context) ([]artapi.ArchiveRestoreUnit, restore.Destination, error) {
			return units, restore.Destination{Configuration: "original"}, nil
		})
}

func (f *restoreBoundaries) lease(t *testing.T, holder string) work.WorkItem {
	t.Helper()
	now := f.service.Now()
	jobs := storekit.Get[[]work.WorkItem](t)(f.db.WorkQueue().Lease(t.Context(), work.WorkLease{
		Kinds: []string{restore.WorkKind}, Holder: holder, Limit: 1, Now: now, Until: now.Add(time.Minute),
	}))
	storekit.Same(t, "one leased restore", 1, len(jobs))
	return jobs[0]
}

func TestUnitRestoreFinalAttemptSettlesFailuresAndKeepsCounters(t *testing.T) {
	for _, tc := range []struct {
		name string
		all  bool
	}{
		{"partial package failure keeps later successes", false},
		{"all failed", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			f := newRestoreBoundaries()
			units := []artapi.ArchiveRestoreUnit{
				restoreTestUnit("libs", 1, 2), restoreTestUnit("libs", 3),
				restoreTestUnit("other", 4), restoreTestUnit("third", 5),
			}
			run := storekit.Get[model.ArchiveExecution](t)(admitRestoreUnits(f.service, ctx, units...))
			var attempts []int64
			f.service.Restorer = restoreStub(func(ctx context.Context, unit artapi.ArchiveRestoreUnit, checks artapi.ArchiveRestoreChecks) error {
				id := unit.Files[0].ID
				attempts = append(attempts, id)
				if tc.all || id == 1 {
					return errRestoreInterrupted
				}
				return f.db.Tx(ctx, func(ctx context.Context) error {
					return checks.Record(ctx, unit.Destinations[0])
				})
			})
			lease := f.lease(t, "final-worker")
			lease.FinalAttempt = true
			storekit.Must(t, f.service.Execute(ctx, lease))
			execution := storekit.Get[model.ArchiveExecution](t)(f.db.Archive().Execution(ctx, run.ID))
			job := storekit.Get[model.ArchiveRestoreJob](t)(f.db.ArchiveRestore().Job(ctx, run.ID))
			storekit.Same(t, "each unit attempted in order", []int64{1, 3, 4, 5}, attempts)
			storekit.Same(t, "cursor counts units", len(units), job.NextUnit)
			storekit.Same(t, "total counts files", int64(5), execution.Total)
			storekit.Same(t, "total selected bytes", int64(45), execution.TotalBytes)
			storekit.Same(t, "terminal progress", 100, execution.Progress())
			storekit.Same(t, "finish recorded", f.service.Now(), execution.Finished)
			var destination restore.Destination
			storekit.Must(t, json.Unmarshal(execution.Destination, &destination))
			if tc.all {
				storekit.Same(t, "terminal failed", model.ExecutionFailed, execution.State)
				storekit.Same(t, "failed files", int64(5), execution.Failed)
				storekit.Same(t, "failed bytes", int64(45), execution.FailureBytes)
				storekit.Same(t, "no bytes successful", int64(0), execution.SuccessBytes)
				storekit.Same(t, "no destination published", restore.Destination{Configuration: "original"}, destination)
			} else {
				storekit.Same(t, "terminal partial failure", model.ExecutionCompleteWithErrors, execution.State)
				storekit.Same(t, "failed package's files", int64(2), execution.Failed)
				storekit.Same(t, "failed package's bytes", int64(9), execution.FailureBytes)
				storekit.Same(t, "successful files", int64(3), execution.Completed)
				storekit.Same(t, "successful bytes", int64(36), execution.SuccessBytes)
				storekit.Same(t, "several published destinations", restore.Destination{Configuration: "original", Mixed: true}, destination)
			}
			storekit.Must(t, f.service.Execute(ctx, lease))
			storekit.Same(t, "terminal replay never reads content", []int64{1, 3, 4, 5}, attempts)
		})
	}
}

var errRestoreInterrupted = errors.New("cold read interrupted")

func TestUnitRestorePublicationRollsBackAtLeaseBoundary(t *testing.T) {
	for _, takeover := range []bool{false, true} {
		name := "expired without takeover"
		if takeover {
			name = "another generation took over"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			f := newRestoreBoundaries()
			cfg := *repo.Defaults(&repo.Config{Key: "libs", Class: repo.Local})
			storekit.Must(t, f.db.Repos().Create(ctx, cfg))
			unit := restoreTestUnit(cfg.Key, 1)
			run := storekit.Get[model.ArchiveExecution](t)(admitRestoreUnits(f.service, ctx, unit))
			original := f.lease(t, "first-worker")
			original.FinalAttempt = true
			staged, resume := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(resume) })
			t.Cleanup(unblock)

			publish := func(ctx context.Context, unit artapi.ArchiveRestoreUnit, checks artapi.ArchiveRestoreChecks) error {
				return f.db.Tx(ctx, func(ctx context.Context) error {
					if _, err := f.db.Items().Create(ctx, artmodel.Item{RepoKey: cfg.Key, Name: "restored.bin", Size: 3}); err != nil {
						return err
					}
					return checks.Record(ctx, unit.Destinations[0])
				})
			}
			firstWorker := f.service
			firstWorker.Restorer = restoreStub(func(ctx context.Context, unit artapi.ArchiveRestoreUnit, checks artapi.ArchiveRestoreChecks) error {
				close(staged)
				select {
				case <-resume:
					return publish(ctx, unit, checks)
				case <-ctx.Done():
					return ctx.Err()
				}
			})
			finished := make(chan error, 1)
			go func() { finished <- firstWorker.Execute(ctx, original) }()
			select {
			case <-staged:
			case err := <-finished:
				t.Fatalf("restore stopped before staging: %v", err)
			case <-time.After(5 * time.Second):
				t.Fatal("restore did not reach staging")
			}
			expires := f.service.Now().Add(time.Minute)
			f.now.Store(&expires)
			var next work.WorkItem
			if takeover {
				next = f.lease(t, "second-worker")
			}
			unblock()
			err := <-finished
			storekit.WantErr(t, err, kernel.ErrConflict)
			storekit.WantErr(t, err, work.ErrUnsettled)

			_, err = f.db.Items().Get(ctx, cfg.Key, false, "restored.bin")
			storekit.WantErr(t, err, kernel.ErrNotFound)
			job := storekit.Get[model.ArchiveRestoreJob](t)(f.db.ArchiveRestore().Job(ctx, run.ID))
			storekit.Same(t, "uncommitted cursor rolled back", 0, job.NextUnit)
			state := storekit.Get[model.ArchiveExecution](t)(f.db.Archive().Execution(ctx, run.ID))
			storekit.Same(t, "old final attempt did not mark work failed", model.ExecutionInProgress, state.State)
			storekit.Same(t, "old worker did not count completion", int64(0), state.Completed)
			storekit.Same(t, "old worker did not count failure", int64(0), state.Failed)
			if !takeover {
				next = f.lease(t, "second-worker")
			}
			f.service.Restorer = restoreStub(publish)
			storekit.Must(t, f.service.Execute(ctx, next))
			_ = storekit.Get[artmodel.Item](t)(f.db.Items().Get(ctx, cfg.Key, false, "restored.bin"))
			state = storekit.Get[model.ArchiveExecution](t)(f.db.Archive().Execution(ctx, run.ID))
			storekit.Same(t, "replacement completed once", int64(1), state.Completed)
			storekit.Same(t, "replacement restored expected bytes", int64(3), state.SuccessBytes)
		})
	}
}

func TestUnitRestorePublicationRefusesTokenExpiredAtCommit(t *testing.T) {
	ctx := t.Context()
	f := newRestoreBoundaries()
	run := storekit.Get[model.ArchiveExecution](t)(admitRestoreUnits(f.service, ctx, restoreTestUnit("libs", 1)))
	lease := f.lease(t, "worker")
	deadline := f.service.Now().Add(time.Second)
	f.service.Refresh = func(ctx context.Context, _ kernel.CredentialReference, _ model.ArchiveExecution) (context.Context, error) {
		return kernel.WithPrincipal(ctx, kernel.Principal{Name: "admin", TokenExpires: deadline}), nil
	}
	f.service.Restorer = restoreStub(func(ctx context.Context, unit artapi.ArchiveRestoreUnit, checks artapi.ArchiveRestoreChecks) error {
		return f.db.Tx(ctx, func(ctx context.Context) error {
			current, err := checks.Authorize(ctx)
			if err != nil {
				return err
			}
			if err := tx.BeforeCommit(ctx, func(context.Context) error {
				f.now.Store(&deadline)
				return nil
			}); err != nil {
				return err
			}
			return checks.Record(current, unit.Destinations[0])
		})
	})
	storekit.WantErr(t, f.service.Execute(ctx, lease), kernel.ErrBadCredentials)
	pending := storekit.Get[model.ArchiveExecution](t)(f.db.Archive().Execution(ctx, run.ID))
	storekit.Same(t, "expired token leaves retryable state", model.ExecutionInProgressWithErrors, pending.State)
	storekit.Same(t, "expired token could not publish bytes", int64(0), pending.SuccessBytes)
	job := storekit.Get[model.ArchiveRestoreJob](t)(f.db.ArchiveRestore().Job(ctx, run.ID))
	storekit.Same(t, "retained work starts at the same unit", 0, job.NextUnit)
}

func TestUnitRestoreAdmissionRollsBackEnqueuedWork(t *testing.T) {
	ctx := t.Context()
	f := newRestoreBoundaries()
	service := f.service
	service.Store = restoreQueueOverride{Store: f.db, queue: restoreEnqueueFault{WorkQueue: f.db.WorkQueue()}}
	run, err := admitRestoreUnits(service, ctx, restoreTestUnit("libs", 1))
	storekit.WantErr(t, err, errRestoreInterrupted)
	storekit.Same(t, "failed admission returns no ID", int64(0), run.ID)
	_, err = f.db.Archive().Execution(ctx, 1)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	_, err = f.db.ArchiveRestore().Job(ctx, 1)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	_, err = f.db.WorkQueue().Get(ctx, restore.WorkKind, strconv.Itoa(1))
	storekit.WantErr(t, err, kernel.ErrNotFound)
}

type restoreQueueOverride struct {
	restore.Store
	queue work.WorkQueue
}

func (s restoreQueueOverride) WorkQueue() work.WorkQueue { return s.queue }

type restoreEnqueueFault struct{ work.WorkQueue }

func (q restoreEnqueueFault) Enqueue(ctx context.Context, kind, key string, payload []byte, at time.Time) error {
	if err := q.WorkQueue.Enqueue(ctx, kind, key, payload, at); err != nil {
		return err
	}
	return errRestoreInterrupted
}
