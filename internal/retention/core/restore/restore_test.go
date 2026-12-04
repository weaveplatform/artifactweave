package restore_test

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/restore"
)

func TestUnitLegacyRestoreNamespaceAndFolders(t *testing.T) {
	paths := []string{"libs/path/file.bin", "libs/path/file.bin"}
	want := []artapi.ArchiveRestorePath{{Namespace: "ns", Repository: "libs", Path: "path/file.bin"}}
	storekit.Same(t, "default namespace and deduplication", want,
		storekit.Get[[]artapi.ArchiveRestorePath](t)(restore.LegacySources("ns", paths, true)))
	storekit.Same(t, "explicit namespace", want,
		storekit.Get[[]artapi.ArchiveRestorePath](t)(restore.LegacySources("ns", []string{"ns/libs/path/file.bin"}, false)))
	for _, bad := range []string{"other/libs/file.bin", "ns/libs/a/../file.bin", "ns/libs/path/folder/", "ns/libs/", "ns/ libs/file.bin"} {
		_, err := restore.LegacySources("ns", []string{bad}, false)
		storekit.WantErr(t, err, model.ErrInvalidRestore)
	}
	_, err := restore.LegacySources("ns", nil, true)
	storekit.WantErr(t, err, model.ErrInvalidRestore)
}

type restoreStub func(context.Context, artapi.ArchiveRestoreUnit, artapi.ArchiveRestoreChecks) error

func (r restoreStub) RestoreArchiveUnit(ctx context.Context, unit artapi.ArchiveRestoreUnit, checks artapi.ArchiveRestoreChecks) error {
	return r(ctx, unit, checks)
}

func TestUnitArchiveRestoreResumesAtCommittedUnit(t *testing.T) {
	ctx := t.Context()
	store := inmem.New()
	at := time.Date(2026, time.October, 15, 0, 0, 0, 0, time.UTC)
	cred := kernel.CredentialReference{Name: "admin", Password: true}
	service := restore.Service{
		Store: store, Now: func() time.Time { return at },
		Refresh: func(ctx context.Context, ref kernel.CredentialReference, _ model.ArchiveExecution) (context.Context, error) {
			storekit.Same(t, "unchanged original credential", cred, ref)
			return ctx, nil
		},
	}
	target := artapi.ArchiveRestoreDestination{Repository: "libs", Incarnation: "initial"}
	sha := strings.Repeat("a", 64)
	entry := func(id int64) artapi.ArchiveRestoreUnit {
		return artapi.ArchiveRestoreUnit{Destinations: []artapi.ArchiveRestoreDestination{target}, Files: []artapi.ArchiveRestoreFile{
			{ID: id, SHA: sha, Size: id},
		}}
	}
	planned := []artapi.ArchiveRestoreUnit{entry(1), entry(2)}
	run := storekit.Get[model.ArchiveExecution](t)(service.Admit(ctx, model.ArchiveRetentionV1, "", cred,
		func(context.Context) ([]artapi.ArchiveRestoreUnit, restore.Destination, error) {
			return planned, restore.Destination{Configuration: "original"}, nil
		}))
	key := strconv.FormatInt(run.ID, 10)
	pending := storekit.Get[work.WorkItem](t)(store.WorkQueue().Get(ctx, restore.WorkKind, key))
	if len(pending.Payload) != 0 {
		t.Fatalf("work item carries private restore plan: %q", pending.Payload)
	}
	lease := func(holder string) work.WorkItem {
		t.Helper()
		items := storekit.Get[[]work.WorkItem](t)(store.WorkQueue().Lease(ctx, work.WorkLease{
			Kinds: []string{restore.WorkKind}, Holder: holder, Now: at, Until: at.Add(time.Minute), Limit: 1,
		}))
		return items[0]
	}

	offline := errors.New("cold read interrupted")
	var calls []int64
	service.Restorer = restoreStub(func(ctx context.Context, unit artapi.ArchiveRestoreUnit, checks artapi.ArchiveRestoreChecks) error {
		id := unit.Files[0].ID
		calls = append(calls, id)
		if id == 2 {
			return offline
		}
		return store.Tx(ctx, func(ctx context.Context) error { return checks.Record(ctx, target) })
	})
	first := lease("first-worker")
	storekit.WantErr(t, service.Execute(ctx, first), offline)
	before := storekit.Get[model.ArchiveExecution](t)(store.Archive().Execution(ctx, run.ID))
	storekit.Same(t, "retrying state", model.ExecutionInProgressWithErrors, before.State)
	storekit.Same(t, "completed first unit", int64(1), before.Completed)
	job := storekit.Get[model.ArchiveRestoreJob](t)(store.ArchiveRestore().Job(ctx, run.ID))
	storekit.Same(t, "durable next unit", 1, job.NextUnit)
	storekit.Must(t, store.WorkQueue().Fail(ctx, restore.WorkKind, key, first.Generation, work.WorkFailure{
		Error: offline.Error(), RetryAt: at, Now: at,
	}))

	service.Restorer = restoreStub(func(ctx context.Context, unit artapi.ArchiveRestoreUnit, checks artapi.ArchiveRestoreChecks) error {
		calls = append(calls, unit.Files[0].ID)
		return store.Tx(ctx, func(ctx context.Context) error { return checks.Record(ctx, target) })
	})
	second := lease("after-restart")
	storekit.Must(t, service.Execute(ctx, second))
	done := storekit.Get[model.ArchiveExecution](t)(store.Archive().Execution(ctx, run.ID))
	storekit.Same(t, "committed unit never retried", []int64{1, 2, 2}, calls)
	storekit.Same(t, "completed job", model.ExecutionComplete, done.State)
	storekit.Same(t, "both restored", int64(2), done.Completed)
	storekit.Same(t, "bytes progress persisted", int64(3), done.SuccessBytes)
}

func TestUnitArchiveRestoreExpandedPlanLimit(t *testing.T) {
	sha := strings.Repeat("c", 64)
	for _, tc := range []struct {
		name  string
		count int
	}{
		{"accepts 30000 expanded files", model.MaxRestoreItems},
		{"rejects 30001 before queue admission", model.MaxRestoreItems + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			store := inmem.New()
			service := restore.Service{
				Store: store,
				Refresh: func(ctx context.Context, _ kernel.CredentialReference, _ model.ArchiveExecution) (context.Context, error) {
					return ctx, nil
				},
			}
			// One resolved manifest can expand past the limit even when
			// the HTTP request holds just one selector.
			unit := artapi.ArchiveRestoreUnit{
				WholeVersion: true, Files: make([]artapi.ArchiveRestoreFile, tc.count),
				Destinations: []artapi.ArchiveRestoreDestination{{Repository: "libs", Incarnation: "initial"}},
			}
			for i := range unit.Files {
				unit.Files[i] = artapi.ArchiveRestoreFile{ID: int64(i + 1), SHA: sha, Size: 1}
			}
			run, err := service.Admit(ctx, model.ArchiveRetentionV1, "", kernel.CredentialReference{Name: "admin", Password: true},
				func(context.Context) ([]artapi.ArchiveRestoreUnit, restore.Destination, error) {
					return []artapi.ArchiveRestoreUnit{unit}, restore.Destination{}, nil
				})
			if tc.count > model.MaxRestoreItems {
				storekit.WantErr(t, err, model.ErrInvalidRestore)
				storekit.Same(t, "no execution ID", int64(0), run.ID)
				stats := storekit.Get[[]work.WorkStats](t)(store.WorkQueue().Stats(ctx))
				storekit.Same(t, "no queued work", 0, len(stats))
				return
			}
			storekit.Must(t, err)
			storekit.Same(t, "admitted counter after expansion", int64(model.MaxRestoreItems), run.Total)
			item := storekit.Get[work.WorkItem](t)(store.WorkQueue().Get(ctx, restore.WorkKind, strconv.FormatInt(run.ID, 10)))
			storekit.Same(t, "ID is sufficient for the queue", 0, len(item.Payload))
		})
	}
}
