package gc_test

import (
	"context"
	"errors"
	"testing"
	"time"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/gc"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/blobtest"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/cold"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

func TestAccColdOrphanGraceAndTransferFence(t *testing.T) {
	ctx := t.Context()
	w := newWorld(t)
	storage := storekit.Get[*fs.Store](t)(fs.New(t.TempDir()))
	c := &gc.Cold{Store: w.db, Blobs: storage, Now: w.now, Grace: time.Minute}
	stagedBytes := []byte("staged bytes without a committed record")
	indexedBytes := []byte("indexed bytes without a reference")
	staged := blobtest.Put(ctx, t, storage, stagedBytes)
	indexed := blobtest.Put(ctx, t, storage, indexedBytes)
	_ = blobtest.Put(ctx, t, w.blobs, stagedBytes)
	_ = blobtest.Put(ctx, t, w.blobs, indexedBytes)
	_ = storekit.Get[blob.Blob](t)(w.db.ColdBlobs().Ref(ctx, blob.Blob{
		Checksums: kernel.Checksums(indexed.Digests), Size: indexed.Size, Created: w.now(),
	}, 0))
	var added, completed int64
	checks := artapi.ArchivePurgeChecks{
		Fence: func(context.Context) error { return nil },
		Record: func(ctx context.Context, change artapi.ArchivePurgeProgress) error {
			w.db.AfterCommit(ctx, func() { added += change.Added; completed += change.Completed })
			return nil
		},
	}
	sweep := func(ctx context.Context) {
		t.Helper()
		failures := storekit.Get[artapi.ArchivePurgeFailures](t)(c.Sweep(ctx, w.now(), 1, checks))
		storekit.Same(t, "no delete failures", artapi.ArchivePurgeFailures{}, failures)
	}

	sweep(ctx)
	w.advance(59 * time.Second)
	sweep(ctx)
	storekit.Same(t, "grace keeps unreferenced content", int64(0), added)

	w.advance(time.Second)
	transfers := cold.Transfers{Leases: w.db.Leases()}
	storekit.Must(t, transfers.With(ctx, staged.Digests.SHA256, func(ctx context.Context) error {
		sweep(ctx)
		storekit.Same(t, "only unheld orphan selected", int64(1), added)
		storekit.Same(t, "only unheld orphan deleted", int64(1), completed)
		storekit.Same(t, "staging bytes held", true, storekit.Get[bool](t)(storage.Exists(ctx, staged.Digests.SHA256)))
		return nil
	}))
	sweep(ctx)
	storekit.Same(t, "released transfer now collected", int64(2), completed)
	for _, info := range []blob.Info{staged, indexed} {
		sha := info.Digests.SHA256
		storekit.Same(t, "cold orphan gone", false, storekit.Get[bool](t)(storage.Exists(ctx, sha)))
		storekit.Same(t, "matching hot bytes remain", true, storekit.Get[bool](t)(w.blobs.Exists(ctx, sha)))
	}
}

func TestAccColdExpiryRollsBackUnrecordedRemovals(t *testing.T) {
	leaseLost := errors.New("purge lease was replaced")
	journalFailed := errors.New("purge progress is unavailable")
	for _, tc := range []struct {
		name       string
		fenceErr   error
		recordErr  error
		missingRef bool
		want       error
	}{
		{name: "lease lost", fenceErr: leaseLost, want: leaseLost},
		{name: "progress write failed", recordErr: journalFailed, want: journalFailed},
		{name: "cold reference missing", missingRef: true, want: kernel.ErrNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			w := newWorld(t)
			storage := storekit.Get[*fs.Store](t)(fs.New(t.TempDir()))
			c := &gc.Cold{Store: w.db, Blobs: storage, Now: w.now, Grace: time.Hour}
			info := blobtest.Put(ctx, t, storage, []byte("retained on failed purge"))
			checksums := kernel.Checksums(info.Digests)
			if !tc.missingRef {
				_ = storekit.Get[blob.Blob](t)(w.db.ColdBlobs().Ref(ctx, blob.Blob{
					Checksums: checksums, Size: info.Size, Created: w.now(),
				}, 1))
			}
			record := storekit.Get[model.ArchivedItem](t)(w.db.ArchivedItems().AddItem(ctx, model.ArchivedItem{
				Namespace: "namespace", ArchivedAt: w.now().Add(-time.Hour), ExpiresAt: w.now().Add(-time.Second),
				ColdBlobSHA256: checksums.SHA256,
				Item:           model.Item{RepoKey: "libs", Path: ".", Name: "artifact.bin", Size: info.Size, Actual: checksums},
			}))
			_, err := c.Sweep(ctx, w.now(), 1, artapi.ArchivePurgeChecks{
				Fence:  func(context.Context) error { return tc.fenceErr },
				Record: func(context.Context, artapi.ArchivePurgeProgress) error { return tc.recordErr },
			})
			storekit.WantErr(t, err, tc.want)
			live := storekit.Get[model.ArchivedItem](t)(w.db.ArchivedItems().Item(ctx, record.ID))
			storekit.Same(t, "archive record survives", record.ID, live.ID)
			storekit.Same(t, "cold bytes survive", true, storekit.Get[bool](t)(storage.Exists(ctx, checksums.SHA256)))
			if !tc.missingRef {
				ref := storekit.Get[blob.Blob](t)(w.db.ColdBlobs().Get(ctx, checksums.SHA256))
				storekit.Same(t, "cold reference survives", int64(1), ref.Refs)
				storekit.Same(t, "cold reference stays live", blob.BlobLive, ref.State)
			}
		})
	}
}

func TestUnitColdSweepRequiresStorageAndExecution(t *testing.T) {
	ctx := t.Context()
	c := &gc.Cold{}
	_, err := c.Sweep(ctx, time.Time{}, 1, artapi.ArchivePurgeChecks{})
	storekit.WantErr(t, err, artapi.ErrColdTierUnavailable)
	c.Blobs = storekit.Get[*fs.Store](t)(fs.New(t.TempDir()))
	_, err = c.Sweep(ctx, time.Time{}, 1, artapi.ArchivePurgeChecks{})
	storekit.WantErr(t, err, kernel.ErrInvalid)
}
