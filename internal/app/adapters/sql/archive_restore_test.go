package sql_test

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	appsql "github.com/weaveplatform/artifactweave/internal/app/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/sql/sqlite"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	artmodel "github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/blobtest"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/platform/work"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/restore"
)

var errInterruptedColdRead = errors.New("cold read interrupted")

type interruptedArchiveReads struct {
	blob.Store
	sha string
}

func (s interruptedArchiveReads) Open(ctx context.Context, sha string) (io.ReadSeekCloser, blob.Info, error) {
	if sha == s.sha {
		return nil, blob.Info{}, errInterruptedColdRead
	}
	return s.Store.Open(ctx, sha)
}

func TestAccArchiveRestoreResumesAfterSQLiteReopen(t *testing.T) {
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "retention.db")
	open := func() *appsql.Store {
		t.Helper()
		return storekit.Get[*appsql.Store](t)(sqlite.Open(ctx, dbPath, sqlite.Options{}))
	}
	s := open()
	t.Cleanup(func() { _ = s.Close() })
	hot := storekit.Get[*fs.Store](t)(fs.New(t.TempDir()))
	cold := storekit.Get[*fs.Store](t)(fs.New(t.TempDir()))
	now := time.Date(2026, time.November, 16, 0, 0, 0, 0, time.UTC)
	p := kernel.Principal{Name: "admin", Admin: true, Password: true}
	service := func(st *appsql.Store, src blob.Store) (restore.Service, artapi.ArchiveRestore) {
		mover := item.NewArchiveRestorer(st, &item.Service{Store: st, Blobs: hot}, src, nil)
		return restore.Service{
			Store: st, Restorer: mover, Now: func() time.Time { return now },
			Refresh: func(ctx context.Context, cred kernel.CredentialReference, _ model.ArchiveExecution) (context.Context, error) {
				storekit.Same(t, "original credential survives restart", p.CredentialReference(), cred)
				return accessapi.WithCaller(ctx, p, &accessapitest.Decider{Admin: true}), nil
			},
		}, mover
	}
	cfg := *repo.Defaults(&repo.Config{Key: "origin", Class: repo.Local})
	storekit.Must(t, s.Repos().Create(ctx, cfg))
	var records []artmodel.ArchivedItem
	var selectors []artapi.ArchiveRestorePath
	for _, name := range []string{"first.bin", "second.bin"} {
		info := blobtest.Put(ctx, t, cold, []byte(name))
		h := kernel.Checksums(info.Digests)
		_ = storekit.Get[blob.Blob](t)(s.ColdBlobs().Ref(ctx, blob.Blob{Checksums: h, Size: info.Size, Created: now}, 1))
		records = append(records, storekit.Get[artmodel.ArchivedItem](t)(s.ArchivedItems().AddItem(ctx, artmodel.ArchivedItem{
			Namespace: "local", ExecutionID: 7, ArchivedAt: now, ColdBlobSHA256: h.SHA256,
			Item: artmodel.Item{RepoKey: cfg.Key, Name: name, Size: info.Size, Actual: h, Created: now},
		})))
		selectors = append(selectors, artapi.ArchiveRestorePath{Namespace: "local", Repository: cfg.Key, Path: name})
	}
	worker, planner := service(s, interruptedArchiveReads{Store: cold, sha: records[1].ColdBlobSHA256})
	run := storekit.Get[model.ArchiveExecution](t)(worker.Admit(ctx, model.ArchiveRetentionV1, "", p.CredentialReference(),
		func(ctx context.Context) ([]artapi.ArchiveRestoreUnit, restore.Destination, error) {
			units, err := planner.PlanArchiveRestore(ctx, artapi.ArchiveRestorePlan{
				Original: true, Selection: artapi.ArchiveRestoreSelection{Paths: selectors, MaxFiles: model.MaxRestoreItems},
			})
			return units, restore.Destination{Configuration: "original"}, err
		}))
	lease := func(holder string) work.WorkItem {
		t.Helper()
		jobs := storekit.Get[[]work.WorkItem](t)(s.WorkQueue().Lease(ctx, work.WorkLease{
			Holder: holder, Kinds: []string{restore.WorkKind}, Limit: 1, Now: now, Until: now.Add(time.Minute),
		}))
		storekit.Same(t, "one leased job", 1, len(jobs))
		storekit.Same(t, "same execution ID", strconv.FormatInt(run.ID, 10), jobs[0].Key)
		return jobs[0]
	}
	storekit.WantErr(t, worker.Execute(ctx, lease("before-restart")), errInterruptedColdRead)
	restored := storekit.Get[artmodel.Item](t)(s.Items().Get(ctx, cfg.Key, false, selectors[0].Path))
	_, err := s.Items().Get(ctx, cfg.Key, false, selectors[1].Path)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	storekit.Must(t, s.Close())

	now = now.Add(2 * time.Minute)
	s = open()
	worker, _ = service(s, cold)
	storekit.Must(t, worker.Execute(ctx, lease("after-restart")))
	status := storekit.Get[model.ArchiveExecution](t)(s.Archive().Execution(ctx, run.ID))
	storekit.Same(t, "same run completed after reopen", model.ExecutionComplete, status.State)
	storekit.Same(t, "completed units", int64(2), status.Completed)
	for i, source := range selectors {
		got := storekit.Get[artmodel.Item](t)(s.Items().Get(ctx, cfg.Key, false, source.Path))
		storekit.Same(t, "restored checksum", records[i].Item.Actual, got.Actual)
		_ = storekit.Get[artmodel.ArchivedItem](t)(s.ArchivedItems().Item(ctx, records[i].ID))
	}
	storekit.Same(t, "previously restored item preserved", restored,
		storekit.Get[artmodel.Item](t)(s.Items().Get(ctx, cfg.Key, false, selectors[0].Path)))
}
