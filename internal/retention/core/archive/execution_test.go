package archive_test

import (
	"context"
	"errors"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	platformmem "github.com/weaveplatform/artifactweave/internal/platform/store/inmem"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/platform/tx"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	retentionmem "github.com/weaveplatform/artifactweave/internal/retention/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/retention/core/archive"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
)

type testArchiveAuthority struct {
	policyAuthority
	denyDelete bool
	hiddenPath string
	expiration time.Time
}

func (a testArchiveAuthority) Name() string { return "editor" }
func (a testArchiveAuthority) Credential() kernel.CredentialReference {
	return kernel.CredentialReference{Name: a.Name(), TokenID: "stored-reference"}
}

func (a testArchiveAuthority) TokenExpiration() time.Time { return a.expiration }

func (a testArchiveAuthority) CanRead(_ artifactsapi.ProjectRepository, path string) bool {
	return path != a.hiddenPath
}

func (a testArchiveAuthority) CanDelete(artifactsapi.ProjectRepository, string) bool {
	return !a.denyDelete
}

type archiveRepository struct{}

func (archiveRepository) ProjectRepository(_ context.Context, key string) (artifactsapi.ProjectRepository, error) {
	return artifactsapi.ProjectRepository{Key: key, Class: repo.Local}, nil
}

type archiveWorkerFixture struct {
	db        *memtx.Store
	store     *retentionmem.Store
	runs      archive.Runs
	clock     atomic.Int64
	expiry    time.Time
	authority atomic.Bool
	enforce   atomic.Bool
	replaced  atomic.Bool
	finalize  func(context.Context) error
	policy    model.ArchivePolicy
}

func newArchiveWorkerFixture(t *testing.T) *archiveWorkerFixture {
	t.Helper()
	db := memtx.New()
	f := &archiveWorkerFixture{db: db, store: retentionmem.New(db)}
	f.clock.Store(time.Date(2026, 12, 4, 10, 1, 0, 0, time.UTC).UnixMicro())
	f.authority.Store(true)
	f.policy = model.ArchivePolicy{
		Key: "old-files", Family: model.ArchiveRetentionV1, Enabled: true,
		Generation: "policy-generation", CronExp: "0 0 * * * ?", Criteria: []byte(`{"aqlQuery":"items.find({})"}`),
	}
	f.runs = archive.Runs{
		Store: f.store, Queue: platformmem.New(db).WorkQueue(), Repositories: archiveRepository{},
		Guard: func(context.Context) error { return nil },
		Authorize: func(_ context.Context, reference *kernel.CredentialReference) (archive.RunAuthority, error) {
			a := testArchiveAuthority{policyAuthority: "platform", denyDelete: f.enforce.Load(), expiration: f.expiry}
			if reference != nil && (!f.authority.Load() || reference.TokenID != a.Credential().TokenID) {
				return nil, kernel.ErrBadCredentials
			}
			return a, nil
		},
		ColdAvailable: true,
		Now:           func() time.Time { return time.UnixMicro(f.clock.Load()) },
		Selection: archive.Selector{Tx: f.store, Items: func(_ context.Context, q artifactsapi.ArchiveItemQuery) ([]artifactsapi.ArchiveItem, error) {
			out := []artifactsapi.ArchiveItem{
				{ID: 1, Repository: "test", Path: "file-1", Size: 7, Updated: storekit.Want(storekit.At(1)), SHA256: "observed-1"},
				{ID: 2, Repository: "test", Path: "file-2", Size: 11, Updated: storekit.Want(storekit.At(1)), SHA256: "observed-2"},
			}
			if q.Probe == nil {
				return out, nil
			}
			for _, v := range out {
				if v.Path == q.Probe.Path {
					if v.ID == 2 && f.replaced.Load() {
						v.SHA256 = "replacement-with-same-id"
					}
					return []artifactsapi.ArchiveItem{v}, nil
				}
			}
			return nil, nil
		}},
	}
	storekit.Must(t, f.store.Archive().CreatePolicy(t.Context(), f.policy))
	return f
}

func (f *archiveWorkerFixture) admitFixture(t *testing.T) model.ArchiveExecution {
	t.Helper()
	run := storekit.Get[archive.RunDetails](t)(f.runs.ManualRun(t.Context(), f.policy.Family, f.policy.Key, false))
	return run.ArchiveExecution
}

func (f *archiveWorkerFixture) commitMove(
	ctx context.Context, req artifactsapi.ArchiveRequest, checks artifactsapi.ArchiveChecks, size int64,
) (artifactsapi.ArchiveResult, error) {
	result := artifactsapi.ArchiveResult{Files: 1, Bytes: size}
	err := f.db.Tx(ctx, func(ctx context.Context) error {
		if err := checks.Authorize(ctx); err != nil {
			return err
		}
		if err := checks.Revalidate(ctx); err != nil {
			return err
		}
		table := memtx.TableOf[int64, int64](f.db, "test_archived")
		table.Put(req.Item.ID, table.Rows[req.Item.ID]+1)
		if f.finalize != nil {
			if err := tx.BeforeCommit(ctx, f.finalize); err != nil {
				return err
			}
		}
		return checks.Record(ctx, result)
	})
	return result, err
}

func (f *archiveWorkerFixture) countMoves(t *testing.T, id int64) int64 {
	t.Helper()
	var count int64
	storekit.Must(t, f.db.Tx(t.Context(), func(context.Context) error {
		count, _ = memtx.TableOf[int64, int64](f.db, "test_archived").Get(id)
		return nil
	}))
	return count
}

func (f *archiveWorkerFixture) lease(t *testing.T, id int64, holder string) work.WorkItem {
	t.Helper()
	now := f.runs.Now()
	item, leased, err := f.runs.Queue.LeaseKey(t.Context(), archive.WorkKind, strconv.FormatInt(id, 10),
		work.WorkLease{Holder: holder, Now: now, Until: now.Add(time.Minute)})
	if err != nil || !leased {
		t.Fatalf("lease = %+v, %t, %v", item, leased, err)
	}
	return item
}

func TestUnitArchiveExecutionFencesExpiredWorkerAndResumesCommittedProgress(t *testing.T) {
	t.Parallel()
	f := newArchiveWorkerFixture(t)
	e := f.admitFixture(t)
	blocked := make(chan struct{})
	release := make(chan struct{})
	var attempts atomic.Int64
	f.runs.Move = func(ctx context.Context, req artifactsapi.ArchiveRequest, _ bool, checks artifactsapi.ArchiveChecks) (artifactsapi.ArchiveResult, error) {
		switch req.Item.ID {
		case 1:
			result, err := f.commitMove(ctx, req, checks, 7)
			if err != nil {
				t.Errorf("publish first archive item: %v", err)
			}
			return result, err
		case 2:
			if attempts.Add(1) == 1 {
				close(blocked)
				select {
				case <-release:
				case <-ctx.Done():
					return artifactsapi.ArchiveResult{}, ctx.Err()
				}
			}
			return f.commitMove(ctx, req, checks, 11)
		default:
			return artifactsapi.ArchiveResult{}, kernel.ErrInvalid
		}
	}
	first := f.lease(t, e.ID, "original-worker")
	worker := make(chan error, 1)
	go func() { worker <- f.runs.Execute(t.Context(), first) }()
	select {
	case <-blocked:
	case err := <-worker:
		t.Fatalf("worker failed before second candidate: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("worker did not stage second candidate")
	}
	before := storekit.Get[model.ArchiveExecution](t)(f.store.Archive().Execution(t.Context(), e.ID))
	if before.Completed != 1 || before.SuccessBytes != 7 || f.countMoves(t, 1) != 1 {
		t.Fatalf("first publication was not recorded with its cursor: %+v", before)
	}

	f.clock.Add(int64(2 * time.Minute / time.Microsecond))
	takeover := f.lease(t, e.ID, "replacement-worker")
	close(release)
	if err := <-worker; !errors.Is(err, kernel.ErrConflict) {
		t.Fatalf("old worker returned %v, want lease conflict", err)
	}
	if moved := f.countMoves(t, 2); moved != 0 {
		t.Fatalf("expired worker published second item %d times", moved)
	}
	storekit.Must(t, f.runs.Execute(t.Context(), takeover))
	after := storekit.Get[model.ArchiveExecution](t)(f.store.Archive().Execution(t.Context(), e.ID))
	if after.State != model.ExecutionComplete || after.Completed != 2 || after.SuccessBytes != 18 ||
		f.countMoves(t, 1) != 1 || f.countMoves(t, 2) != 1 {
		t.Fatalf("replacement did not settle exactly two publications: %+v", after)
	}
}

func TestUnitArchiveExecutionRecordsPartialFailure(t *testing.T) {
	t.Parallel()
	f := newArchiveWorkerFixture(t)
	e := f.admitFixture(t)
	f.runs.Move = func(ctx context.Context, req artifactsapi.ArchiveRequest, _ bool, checks artifactsapi.ArchiveChecks) (artifactsapi.ArchiveResult, error) {
		if req.Item.ID == 2 {
			return artifactsapi.ArchiveResult{}, blob.ErrNotFound
		}
		return f.commitMove(ctx, req, checks, 7)
	}
	storekit.Must(t, f.runs.Execute(t.Context(), f.lease(t, e.ID, "worker")))
	got := storekit.Get[model.ArchiveExecution](t)(f.store.Archive().Execution(t.Context(), e.ID))
	if got.State != model.ExecutionCompleteWithErrors || got.Total != 2 || got.Completed != 1 || got.Failed != 1 ||
		got.TotalBytes != 18 || got.SuccessBytes != 7 || got.FailureBytes != 11 ||
		got.TriggeredBy != "editor" || !got.Finished.Equal(f.runs.Now()) {
		t.Fatalf("partial run disagrees with published content: %+v", got)
	}
	unit := storekit.Get[model.ArchiveRunUnit](t)(f.store.ArchiveRuns().Unit(t.Context(), e.ID, 2))
	if unit.State != model.ArchiveUnitFailed || unit.Reason != "blob_unavailable" || f.countMoves(t, 2) != 0 {
		t.Fatalf("failed unit was not recorded: %+v", unit)
	}
}

func TestUnitArchiveExecutionFencesAfterDomainFinalization(t *testing.T) {
	t.Parallel()
	f := newArchiveWorkerFixture(t)
	e := f.admitFixture(t)
	f.finalize = func(context.Context) error {
		f.clock.Add(int64(time.Minute / time.Microsecond))
		return nil
	}
	f.runs.Move = func(ctx context.Context, req artifactsapi.ArchiveRequest, _ bool, checks artifactsapi.ArchiveChecks) (artifactsapi.ArchiveResult, error) {
		return f.commitMove(ctx, req, checks, 7)
	}
	item := f.lease(t, e.ID, "worker")
	item.FinalAttempt = true
	if err := f.runs.Execute(t.Context(), item); !errors.Is(err, kernel.ErrConflict) || !errors.Is(err, work.ErrUnsettled) {
		t.Fatalf("worker expired during finalization: %v", err)
	}
	run := storekit.Get[model.ArchiveExecution](t)(f.store.Archive().Execution(t.Context(), e.ID))
	unit := storekit.Get[model.ArchiveRunUnit](t)(f.store.ArchiveRuns().Unit(t.Context(), e.ID, 1))
	if run.Completed != 0 || unit.State != model.ArchiveUnitPending || f.countMoves(t, 1) != 0 {
		t.Fatalf("expired lease committed content or progress: %+v, %+v", run, unit)
	}
}

func TestUnitArchiveExecutionRechecksAdmissionCredentialAndItemIdentity(t *testing.T) {
	t.Parallel()
	t.Run("credential_revoked_during_staging", func(t *testing.T) {
		f := newArchiveWorkerFixture(t)
		e := f.admitFixture(t)
		f.runs.Move = func(ctx context.Context, req artifactsapi.ArchiveRequest, _ bool, checks artifactsapi.ArchiveChecks) (artifactsapi.ArchiveResult, error) {
			if req.Item.ID == 2 {
				// The second move had already started. Revoke before its
				// publication callback restores the original credential.
				f.authority.Store(false)
				return f.commitMove(ctx, req, checks, 11)
			}
			return f.commitMove(ctx, req, checks, 7)
		}

		storekit.Must(t, f.runs.Execute(t.Context(), f.lease(t, e.ID, "worker")))
		run := storekit.Get[archive.RunDetails](t)(f.runs.Get(t.Context(), e.PolicyFamily, e.ID))
		if run.State != model.ExecutionFailed || run.Reason != model.ArchiveAuthorityEnded ||
			run.Completed != 1 || run.SuccessBytes != 7 || run.Failed != 0 || f.countMoves(t, 2) != 0 {
			t.Fatalf("revoked credential affected the second item: %+v", run)
		}
	})
	t.Run("content_replaced_with_same_id_during_staging", func(t *testing.T) {
		f := newArchiveWorkerFixture(t)
		e := f.admitFixture(t)
		f.runs.Move = func(ctx context.Context, req artifactsapi.ArchiveRequest, _ bool, checks artifactsapi.ArchiveChecks) (artifactsapi.ArchiveResult, error) {
			if req.Item.ID == 2 {
				f.replaced.Store(true)
				return f.commitMove(ctx, req, checks, 11)
			}
			return f.commitMove(ctx, req, checks, 7)
		}

		storekit.Must(t, f.runs.Execute(t.Context(), f.lease(t, e.ID, "worker")))
		run := storekit.Get[archive.RunDetails](t)(f.runs.Get(t.Context(), e.PolicyFamily, e.ID))
		second := storekit.Get[model.ArchiveRunUnit](t)(f.store.ArchiveRuns().Unit(t.Context(), e.ID, 2))
		if run.State != model.ExecutionCompleteWithErrors || run.Completed != 1 || run.Failed != 1 ||
			run.FailureBytes != 11 || second.Reason != "selection_changed" || f.countMoves(t, 2) != 0 {
			t.Fatalf("replacement affected or counted incorrectly: %+v, %+v", run, second)
		}
	})
}

func TestUnitArchiveExecutionRejectsTokenExpiryBeforeCommit(t *testing.T) {
	t.Parallel()
	f := newArchiveWorkerFixture(t)
	f.expiry = f.runs.Now().Add(time.Second)
	e := f.admitFixture(t)
	f.finalize = func(context.Context) error {
		f.clock.Add(time.Second.Microseconds())
		return nil
	}
	f.runs.Move = func(ctx context.Context, req artifactsapi.ArchiveRequest, _ bool, checks artifactsapi.ArchiveChecks) (artifactsapi.ArchiveResult, error) {
		return f.commitMove(ctx, req, checks, 7)
	}
	storekit.Must(t, f.runs.Execute(t.Context(), f.lease(t, e.ID, "worker")))
	run := storekit.Get[archive.RunDetails](t)(f.runs.Get(t.Context(), e.PolicyFamily, e.ID))
	if run.State != model.ExecutionFailed || run.Reason != model.ArchiveAuthorityEnded ||
		run.Completed != 0 || f.countMoves(t, 1) != 0 {
		t.Fatalf("expired token committed content or progress: %+v", run)
	}
}

func TestUnitArchiveRunReportsRequireFamilyKeyAndCurrentProject(t *testing.T) {
	t.Parallel()
	f := newArchiveWorkerFixture(t)
	ctx := t.Context()
	scope := policyAuthority("alpha")
	incarnation := "alpha-current"
	f.runs.Authorize = func(context.Context, *kernel.CredentialReference) (archive.RunAuthority, error) {
		return testArchiveAuthority{policyAuthority: scope}, nil
	}
	f.runs.ProjectIncarnation = func(context.Context, string) (string, error) { return incarnation, nil }
	p := model.ArchivePolicy{
		Key: f.policy.Key, Family: model.ArchiveSmartV2, ProjectKey: "alpha", Generation: "alpha-policy",
	}
	run := storekit.Get[model.ArchiveExecution](t)(f.store.Archive().CreateExecution(ctx, model.ArchiveExecution{
		PolicyKey: p.Key, PolicyFamily: p.Family, ProjectKey: p.ProjectKey, PolicyGeneration: p.Generation,
		Kind: model.ExecutionArchive, State: model.ExecutionComplete,
	}))
	storekit.Must(t, f.store.ArchiveRuns().CreateRun(ctx, model.ArchiveRunState{
		RunID: run.ID, NextUnit: 1, Snapshot: model.ArchiveRunSnapshot{
			Policy: p, ProjectIncarnation: incarnation, SelectedAt: f.runs.Now(),
		},
	}))

	units, next, err := f.runs.Units(ctx, p.Family, p.Key, run.ID, kernel.Page{})
	if err != nil || len(units) != 0 || next != "" {
		t.Fatalf("authorized empty report = %v, %q, %v", units, next, err)
	}
	_, _, err = f.runs.Units(ctx, p.Family, "different-key", run.ID, kernel.Page{})
	storekit.WantErr(t, err, kernel.ErrNotFound)
	_, err = f.runs.Get(ctx, model.ArchiveRetentionV1, run.ID)
	storekit.WantErr(t, err, kernel.ErrForbidden)
	scope = "beta"
	_, err = f.runs.Get(ctx, p.Family, run.ID)
	storekit.WantErr(t, err, kernel.ErrForbidden)
	scope = "alpha"
	incarnation = "alpha-recreated"
	_, err = f.runs.Get(ctx, p.Family, run.ID)
	storekit.WantErr(t, err, kernel.ErrForbidden)
	scope = "platform"
	_, err = f.runs.Get(ctx, model.ArchiveRetentionV1, run.ID)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	got := storekit.Get[archive.RunDetails](t)(f.runs.Get(ctx, p.Family, run.ID))
	if got.ID != run.ID || got.ProjectKey != p.ProjectKey {
		t.Fatalf("platform administration saw wrong archive run: %+v", got)
	}
}
