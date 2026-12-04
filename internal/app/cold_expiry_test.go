package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/app/config"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/gc"
	artmodel "github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/blobtest"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/cold"
	"github.com/weaveplatform/artifactweave/internal/platform/schedule"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/retention/core/model"
	"github.com/weaveplatform/artifactweave/internal/retention/core/port"
)

func TestUnitColdMirrorRepairFence(t *testing.T) {
	ctx := t.Context()
	s := inmem.New()
	run := guardColdRepair(s.ColdBlobs(), s.Leases())
	sha := strings.Repeat("1", 64)
	calls := 0
	repair := func(context.Context) error { calls++; return nil }

	storekit.Must(t, run(ctx, sha, repair))
	storekit.Same(t, "unpublished bytes defer repair", 0, calls)
	_ = storekit.Get[blob.Blob](t)(s.ColdBlobs().Ref(ctx, blob.Blob{
		Checksums: kernel.Checksums{SHA256: sha}, Size: 42, Created: time.Now(),
	}, 1))
	storekit.Must(t, run(ctx, sha, repair))
	storekit.Same(t, "live cold bytes can repair", 1, calls)

	transfers := cold.Transfers{Leases: s.Leases()}
	storekit.Must(t, transfers.With(ctx, sha, func(ctx context.Context) error {
		return run(ctx, sha, repair)
	}))
	storekit.Same(t, "active transfer defers repair", 1, calls)

	row := storekit.Get[blob.Blob](t)(s.ColdBlobs().Unref(ctx, sha, 1))
	_ = storekit.Get[blob.Blob](t)(s.ColdBlobs().MarkDeleting(ctx, row, time.Now()))
	storekit.Must(t, run(ctx, sha, repair))
	storekit.Same(t, "purge owns pending deletion", 1, calls)
}

func TestAccConfiguredGCCadenceRunsColdPurge(t *testing.T) {
	ctx := t.Context()
	cfg := testConfig(t)
	cfg.ColdBlob = config.Blob{BlobBackend: config.BlobBackend{Backend: "fs"}}
	rt, _ := cleanupRuntime(t, cfg)
	ref := schedule.Reference{Kind: gc.ScheduleKind, Key: "gcConfig"}
	_ = storekit.Get[schedule.State](t)(rt.scheduler.Configure(ctx, ref, gc.DefaultCron, "", false))
	at := time.Now().UTC()
	data := []byte("shared physical digest across tiers")
	hot := blobtest.Put(ctx, t, rt.Blobs, data)
	cold := blobtest.Put(ctx, t, rt.coldBlobs, data)
	sha := hot.Digests.SHA256
	storekit.Same(t, "hot and cold copies share a digest", sha, cold.Digests.SHA256)
	row := blob.Blob{Checksums: kernel.Checksums(hot.Digests), Size: hot.Size, Created: at.Add(-time.Hour)}
	_ = storekit.Get[blob.Blob](t)(rt.Store.Blobs().Ref(ctx, row, 1))
	_ = storekit.Get[blob.Blob](t)(rt.Store.ColdBlobs().Ref(ctx, row, 1))
	record := storekit.Get[artmodel.ArchivedItem](t)(rt.Store.ArchivedItems().AddItem(ctx, artmodel.ArchivedItem{
		Namespace: "archive", ArchivedAt: at.Add(-time.Hour), ExpiresAt: at.Add(-time.Minute),
		ColdBlobSHA256: sha, Item: artmodel.Item{RepoKey: "archives", Name: "file.bin", Actual: row.Checksums, Size: row.Size},
	}))
	listRuns := func() []model.ArchiveExecution {
		t.Helper()
		rows, _, err := rt.Store.Archive().Executions(ctx, port.ExecutionFilter{Kind: model.ExecutionPurge}, kernel.Page{})
		storekit.Must(t, err)
		return rows
	}

	_ = storekit.Get[gc.Report](t)(rt.Artifacts.GC().Run(ctx))
	_ = storekit.Get[artmodel.ArchivedItem](t)(rt.Store.ArchivedItems().Item(ctx, record.ID))
	storekit.Same(t, "manual GC leaves cold records alone", 0, len(listRuns()))

	cron := "* * * * * ?"
	_ = storekit.Get[artapi.StoragePolicyResult](t)((gc.Policies{Store: rt.Store}).Apply(ctx, artapi.StoragePolicyChange{GCCron: &cron}, at))
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	for {
		runs := listRuns()
		if len(runs) == 1 && runs[0].State == model.ExecutionComplete {
			storekit.Same(t, "scheduled purge completed one unit", int64(1), runs[0].Completed)
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-deadline.C:
			t.Fatalf("configured GC cron did not complete one cold purge: %+v", runs)
		case <-ticker.C:
		}
	}
	_, err := rt.Store.ArchivedItems().Item(ctx, record.ID)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	storekit.Same(t, "cold bytes reclaimed", false, storekit.Get[bool](t)(rt.coldBlobs.Exists(ctx, sha)))
	storekit.Same(t, "matching hot digest remains", true, storekit.Get[bool](t)(rt.Blobs.Exists(ctx, sha)))
}
