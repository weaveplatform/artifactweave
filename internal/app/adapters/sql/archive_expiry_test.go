package sql_test

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	appsql "github.com/weaveplatform/artifactweave/internal/app/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/sql/postgres"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/sql/sqlite"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/gc"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	artmodel "github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/blobtest"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/mirror"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/session"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/retention/core/archive"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/port"
)

func TestAccColdPurgeRestart(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "archive.db")
		proveColdPurgeRestart(t, func() (*appsql.Store, error) {
			return sqlite.Open(t.Context(), path, sqlite.Options{})
		})
	})
	t.Run("postgres", func(t *testing.T) {
		dsn := sqltest.ScratchDSN(t, sqltest.PostgresDSN(t))
		proveColdPurgeRestart(t, func() (*appsql.Store, error) {
			return postgres.Open(t.Context(), dsn, postgres.Options{})
		})
	})
}

type purgeFixture struct {
	store     *appsql.Store
	hot       blob.Store
	cold      *mirror.Store
	secondary *failColdDelete
	now       func() time.Time
}

func (f purgeFixture) purger() archive.Purger {
	return archive.Purger{
		Store: f.store, PageSize: 1, Now: f.now,
		Expiry: &gc.Cold{Store: f.store, Blobs: f.cold, Now: f.now},
	}
}

func (f purgeFixture) add(t *testing.T, name string, expires time.Time, info blob.Info) artmodel.ArchivedItem {
	t.Helper()
	ctx := t.Context()
	hashes := kernel.Checksums(info.Digests)
	_ = storekit.Get[blob.Blob](t)(f.store.ColdBlobs().Ref(ctx, blob.Blob{
		Checksums: hashes, Size: info.Size, Created: f.now(),
	}, 1))
	return storekit.Get[artmodel.ArchivedItem](t)(f.store.ArchivedItems().AddItem(ctx, artmodel.ArchivedItem{
		Namespace: "archive", PolicyKey: "retention", ExecutionID: 102,
		ArchivedAt: f.now().AddDate(0, -2, 0), ExpiresAt: expires, ColdBlobSHA256: info.Digests.SHA256,
		Item: artmodel.Item{RepoKey: "libs", Name: name, Actual: hashes, Size: info.Size},
	}))
}

func proveColdPurgeRestart(t *testing.T, open func() (*appsql.Store, error)) {
	t.Helper()
	ctx := t.Context()
	at := time.Date(2026, time.November, 13, 1, 0, 0, 0, time.UTC)
	hot := storekit.Get[*fs.Store](t)(fs.New(t.TempDir()))
	firstPath, secondPath := t.TempDir(), t.TempDir()
	primary := storekit.Get[*fs.Store](t)(fs.New(firstPath))
	failing := &failColdDelete{Store: storekit.Get[*fs.Store](t)(fs.New(secondPath))}
	f := purgeFixture{
		store: storekit.Get[*appsql.Store](t)(open()), hot: hot, secondary: failing,
		now: func() time.Time { return at },
	}
	t.Cleanup(func() { _ = f.store.Close() })
	f.cold = archiveTestMirror(t, f.store, primary, failing)
	_ = storekit.Get[model.ArchiveExecution](t)(f.store.Archive().CreateExecution(ctx, model.ArchiveExecution{
		Kind: model.ExecutionArchive, State: model.ExecutionInProgress, Started: at,
	}))
	_ = storekit.Get[model.ArchiveExecution](t)(f.store.Archive().CreateExecution(ctx, model.ArchiveExecution{
		Kind: model.ExecutionRestore, State: model.ExecutionComplete, Started: at,
	}))

	shared := blobtest.Put(ctx, t, f.cold, []byte("same bytes in two archived items"))
	failed := blobtest.Put(ctx, t, f.cold, []byte("one replica refuses deletion"))
	restore := blobtest.Put(ctx, t, f.cold, []byte("restore stays in the cold read"))
	keptHot := blobtest.Put(ctx, t, hot, []byte("one replica refuses deletion"))
	failedSHA, restoreSHA := failed.Digests.SHA256, restore.Digests.SHA256
	f.secondary.sha = failedSHA
	_ = storekit.Get[blob.Blob](t)(f.store.Blobs().Ref(ctx, blob.Blob{
		Checksums: kernel.Checksums(keptHot.Digests), Size: keptHot.Size, Created: at,
	}, 1))

	old := f.add(t, "shared-old", at.Add(-time.Second), shared)
	broken := f.add(t, "failed", at.Add(-time.Microsecond), failed)
	reader := f.add(t, "restoring", at.Add(-time.Microsecond), restore)
	survivor := f.add(t, "shared-survivor", time.Time{}, shared)
	boundary := f.add(t, "cutoff", at, shared)
	after := f.add(t, "after-cutoff", at.Add(time.Microsecond), shared)
	firstPage := storekit.Get[[]artmodel.ArchivedItem](t)(f.store.ArchivedItems().ExpiredItems(ctx, at, 1))
	storekit.Same(t, "first strict expiry page", old.ID, firstPage[0].ID)

	held := startHeldRestore(t, f, reader)
	err := f.purger().Run(ctx)
	if err == nil || !strings.Contains(err.Error(), errColdDelete.Error()) {
		t.Fatalf("run error = %v, want secondary delete failure", err)
	}
	run := purgeExecution(t, f.store)
	storekit.Same(t, "run type", model.ExecutionPurge, run.Kind)
	storekit.Same(t, "failed state", model.ExecutionInProgressWithErrors, run.State)
	storekit.Same(t, "one unit per record over three pages", int64(3), run.Total)
	storekit.Same(t, "shared record completed", int64(1), run.Completed)
	storekit.Same(t, "one retryable delete failure", int64(1), run.Failed)
	storekit.Same(t, "failed bytes", failed.Size, run.FailureBytes)
	storekit.Same(t, "no cold bytes freed", int64(0), run.SuccessBytes)
	storekit.Same(t, "retryable failure is pending progress", 33, run.Progress())
	assertColdPurgeIndexes(t, f, old, broken, reader, survivor, boundary, after)
	storekit.Same(t, "held cold bytes remain", true, storekit.Get[bool](t)(f.cold.Exists(ctx, restoreSHA)))

	held.release()
	storekit.Must(t, <-held.done)
	readArchiveBytes(t, hot, restoreSHA, "restore stays in the cold read")
	storekit.Must(t, f.store.Close())

	f.store = storekit.Get[*appsql.Store](t)(open())
	f.cold = archiveTestMirror(t, f.store, storekit.Get[*fs.Store](t)(fs.New(firstPath)),
		storekit.Get[*fs.Store](t)(fs.New(secondPath)))
	storekit.Same(t, "durable status after reopen", run, purgeExecution(t, f.store))
	storekit.Must(t, f.purger().Run(ctx))
	retried := purgeExecution(t, f.store)
	storekit.Same(t, "same run retried", run.ID, retried.ID)
	storekit.Same(t, "complete after retry", model.ExecutionComplete, retried.State)
	storekit.Same(t, "pages counted once", run.Total, retried.Total)
	storekit.Same(t, "all three completed", retried.Total, retried.Completed)
	storekit.Same(t, "no retry failures remain", int64(0), retried.Failed)
	storekit.Same(t, "reclaimed last references", failed.Size+restore.Size, retried.SuccessBytes)
	storekit.Same(t, "failed bytes reset", int64(0), retried.FailureBytes)
	for _, sha := range []string{failedSHA, restoreSHA} {
		row := storekit.Get[blob.Blob](t)(f.store.ColdBlobs().Get(ctx, sha))
		storekit.Same(t, "cold tombstone", blob.BlobDeleted, row.State)
		storekit.Same(t, "no cold copies", false, storekit.Get[bool](t)(f.cold.Exists(ctx, sha)))
		replicas := storekit.Get[[]mirror.BlobReplica](t)(f.store.ColdReplicas().ForBlob(ctx, sha))
		storekit.Same(t, "no replica rows", 0, len(replicas))
	}
	readArchiveBytes(t, hot, failedSHA, "one replica refuses deletion")
	storekit.Same(t, "hot ref stays live", int64(1),
		storekit.Get[blob.Blob](t)(f.store.Blobs().Get(ctx, failedSHA)).Refs)
	source := item.NewArchiveRestoreSource(f.store, hot, f.cold)
	storekit.Must(t, source.StageRestore(ctx, survivor.ID, shared.Digests.SHA256))
	readArchiveBytes(t, hot, shared.Digests.SHA256, "same bytes in two archived items")
	storekit.WantErr(t, source.StageRestore(ctx, reader.ID, restoreSHA), kernel.ErrNotFound)
	storekit.Must(t, f.purger().Run(ctx))
	storekit.Same(t, "idle retry keeps execution", retried, purgeExecution(t, f.store))
}

func assertColdPurgeIndexes(t *testing.T, f purgeFixture, expired, failed, held, survivor, boundary, after artmodel.ArchivedItem) {
	t.Helper()
	ctx := t.Context()
	for _, record := range []artmodel.ArchivedItem{expired, failed, held} {
		_, err := f.store.ArchivedItems().Item(ctx, record.ID)
		storekit.WantErr(t, err, kernel.ErrNotFound)
	}
	for _, record := range []artmodel.ArchivedItem{survivor, boundary, after} {
		_ = storekit.Get[artmodel.ArchivedItem](t)(f.store.ArchivedItems().Item(ctx, record.ID))
	}
	shared := storekit.Get[blob.Blob](t)(f.store.ColdBlobs().Get(ctx, survivor.ColdBlobSHA256))
	storekit.Same(t, "three retained cold references", int64(3), shared.Refs)
	for _, record := range []artmodel.ArchivedItem{failed, held} {
		row := storekit.Get[blob.Blob](t)(f.store.ColdBlobs().Get(ctx, record.ColdBlobSHA256))
		storekit.Same(t, "retryable deleting state", blob.BlobDeleting, row.State)
		storekit.Same(t, "last ref released", int64(0), row.Refs)
	}
	replicas := storekit.Get[[]mirror.BlobReplica](t)(f.store.ColdReplicas().ForBlob(ctx, failed.ColdBlobSHA256))
	storekit.Same(t, "only failed member remains", 1, len(replicas))
	storekit.Same(t, "secondary keeps tombstone", "secondary", replicas[0].Member)
	storekit.Same(t, "replica deletion pending", mirror.ReplicaDeleting, replicas[0].State)
}

func purgeExecution(t *testing.T, store *appsql.Store) model.ArchiveExecution {
	t.Helper()
	runs := storekit.Pages(t, 1, func(p kernel.Page) ([]model.ArchiveExecution, string, error) {
		return store.Archive().Executions(t.Context(), port.ExecutionFilter{Kind: model.ExecutionPurge}, p)
	})
	storekit.Same(t, "one standalone purge execution", 1, len(runs))
	return runs[0]
}

func archiveTestMirror(t *testing.T, store *appsql.Store, primary, secondary blob.Store) *mirror.Store {
	t.Helper()
	return storekit.Get[*mirror.Store](t)(mirror.New(mirror.Options{
		Members: []mirror.Member{
			{Name: "primary", Store: primary, WriteEnabled: true},
			{Name: "secondary", Store: secondary, WriteEnabled: true},
		},
		Redundancy: 2, WriteQuorum: 1, SynchronousCommit: true,
		Sessions: session.NewMemory(), Replicas: store.ColdReplicas(), Blobs: store.ColdBlobs(),
	}))
}

func readArchiveBytes(t *testing.T, s blob.Store, sha, expected string) {
	t.Helper()
	rc, _, err := s.Open(t.Context(), sha)
	storekit.Must(t, err)
	raw, err := io.ReadAll(rc)
	storekit.Must(t, errors.Join(err, rc.Close()))
	storekit.Same(t, "verified bytes", expected, string(raw))
}

var errColdDelete = errors.New("cold member unavailable")

type failColdDelete struct {
	blob.Store
	sha    string
	failed atomic.Bool
}

func (s *failColdDelete) Delete(ctx context.Context, sha string) error {
	if s.sha == sha && s.failed.CompareAndSwap(false, true) {
		return errColdDelete
	}
	return s.Store.Delete(ctx, sha)
}

type heldRestore struct {
	done    chan error
	release func()
}

func startHeldRestore(t *testing.T, f purgeFixture, record artmodel.ArchivedItem) heldRestore {
	t.Helper()
	ctx := t.Context()
	reading, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	t.Cleanup(release)
	source := item.NewArchiveRestoreSource(f.store, f.hot, heldArchiveStore{Store: f.cold, reading: reading, resume: resume})
	done := make(chan error, 1)
	go func() { done <- source.StageRestore(ctx, record.ID, record.ColdBlobSHA256) }()
	select {
	case <-reading:
	case err := <-done:
		t.Fatalf("restore did not reach the cold read: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("restore did not reach the cold read")
	}
	return heldRestore{done: done, release: release}
}

type heldArchiveStore struct {
	blob.Store
	reading chan<- struct{}
	resume  <-chan struct{}
}

func (s heldArchiveStore) Open(ctx context.Context, sha string) (io.ReadSeekCloser, blob.Info, error) {
	rc, info, err := s.Store.Open(ctx, sha)
	if err != nil {
		return nil, info, err
	}
	return &heldArchiveReader{ReadSeekCloser: rc, wait: sync.OnceFunc(func() {
		close(s.reading)
		select {
		case <-ctx.Done():
		case <-s.resume:
		}
	})}, info, nil
}

type heldArchiveReader struct {
	io.ReadSeekCloser
	wait func()
}

func (r *heldArchiveReader) Read(b []byte) (int, error) {
	r.wait()
	return r.ReadSeekCloser.Read(b)
}
