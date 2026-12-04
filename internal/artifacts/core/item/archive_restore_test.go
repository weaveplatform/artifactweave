package item

import (
	"context"
	"io"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/blobtest"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

func TestAccArchiveRestoreUnit(t *testing.T) {
	t.Run("verified package publishes bytes properties and memberships", func(t *testing.T) {
		w, archived, unit, records := archivedRestoreUnit(t)
		restorer := NewArchiveRestorer(w.db, w.svc, archived, nil)
		checked := 0
		storekit.Must(t, restorer.RestoreArchiveUnit(t.Context(), unit, artapi.ArchiveRestoreChecks{
			Authorize: restoreAdmin,
			Record: func(ctx context.Context, target artapi.ArchiveRestoreDestination) error {
				storekit.Same(t, "recorded destination", unit.Destinations[0], target)
				w.db.AfterCommit(ctx, func() { checked++ })
				return nil
			},
		}))
		storekit.Same(t, "progress committed once", 1, checked)
		p := storekit.Get[model.Package](t)(w.db.Packages().Find(t.Context(), w.loc.Key, records[0].PackageName))
		v := storekit.Get[model.PackageVersion](t)(w.db.Packages().Version(t.Context(), p.ID, records[0].PackageVersion))
		wantMembers := make([]int64, 0, len(records))
		for _, record := range records {
			got := storekit.Get[model.Item](t)(w.db.Items().Get(t.Context(), w.loc.Key, false, record.Item.FullPath()))
			wantMembers = append(wantMembers, got.ID)
			props := storekit.Get[model.Properties](t)(w.db.Items().Properties(t.Context(), got.ID))
			storekit.Same(t, "restored properties", record.Properties, props)
			rc, _, err := w.svc.Blobs.Open(t.Context(), got.Actual.SHA256)
			storekit.Must(t, err)
			raw := storekit.Get[[]byte](t)(io.ReadAll(rc))
			storekit.Must(t, rc.Close())
			storekit.Same(t, "restored bytes", got.Name, string(raw))
			_ = storekit.Get[model.ArchivedItem](t)(w.db.ArchivedItems().Item(t.Context(), record.ID))
			ref := storekit.Get[blob.Blob](t)(w.db.ColdBlobs().Get(t.Context(), got.Actual.SHA256))
			storekit.Same(t, "cold reference preserved", int64(1), ref.Refs)
		}
		gotMembers := storekit.Get[[]int64](t)(w.db.Packages().Files(t.Context(), v.ID))
		storekit.Same(t, "complete package membership", wantMembers, gotMembers)
	})

	t.Run("authority lost during cold read rolls back publication", func(t *testing.T) {
		w, archived, unit, records := archivedRestoreUnit(t)
		revoked := false
		sha := records[1].ColdBlobSHA256
		coldStore := &archiveOpenHook{Store: archived, sha: sha, hook: func(reader io.ReadSeekCloser) io.ReadSeekCloser {
			revoked = true
			return reader
		}}
		restorer := NewArchiveRestorer(w.db, w.svc, coldStore, nil)
		checks := artapi.ArchiveRestoreChecks{
			Authorize: func(ctx context.Context) (context.Context, error) {
				if revoked {
					return ctx, kernel.ErrForbidden
				}
				return restoreAdmin(ctx)
			},
			Record: func(context.Context, artapi.ArchiveRestoreDestination) error {
				t.Fatal("refused archive restore recorded progress")
				return nil
			},
		}
		storekit.WantErr(t, restorer.RestoreArchiveUnit(t.Context(), unit, checks), kernel.ErrForbidden)
		for _, record := range records {
			_, err := w.db.Items().Get(t.Context(), w.loc.Key, false, record.Item.FullPath())
			storekit.WantErr(t, err, kernel.ErrNotFound)
			_ = storekit.Get[model.ArchivedItem](t)(w.db.ArchivedItems().Item(t.Context(), record.ID))
		}
	})
	t.Run("destination project lifetime changes during cold read", func(t *testing.T) {
		w, archived, unit, records := archivedRestoreUnit(t)
		ctx := t.Context()
		cfg := w.loc
		cfg.ProjectKey = "owner"
		storekit.Must(t, w.db.Repos().Update(ctx, cfg))
		unit.Destinations[0].ProjectKey = cfg.ProjectKey
		unit.Destinations[0].ProjectIncarnation = "owner-before"
		projectLifetime := "owner-before"
		projects := &accessapitest.Projects{IncarnationFunc: func(context.Context, string) (string, error) {
			return projectLifetime, nil
		}}
		src := &archiveOpenHook{Store: archived, sha: records[1].ColdBlobSHA256, hook: func(reader io.ReadSeekCloser) io.ReadSeekCloser {
			projectLifetime = "owner-after"
			return reader
		}}
		restorer := NewArchiveRestorer(w.db, w.svc, src, projects)
		storekit.WantErr(t, restorer.RestoreArchiveUnit(ctx, unit, artapi.ArchiveRestoreChecks{
			Authorize: restoreAdmin,
			Record: func(context.Context, artapi.ArchiveRestoreDestination) error {
				t.Fatal("changed project lifetime published restore progress")
				return nil
			},
		}), kernel.ErrConflict)
		for _, record := range records {
			_, err := w.db.Items().Get(ctx, cfg.Key, false, record.Item.FullPath())
			storekit.WantErr(t, err, kernel.ErrNotFound)
		}
	})
}

func restoreAdmin(ctx context.Context) (context.Context, error) {
	p := kernel.Principal{Name: "archive-admin", Admin: true, Password: true}
	return accessapi.WithCaller(ctx, p, &accessapitest.Decider{Admin: true}), nil
}

func archivedRestoreUnit(t *testing.T) (*world, blob.Store, artapi.ArchiveRestoreUnit, []model.ArchivedItem) {
	t.Helper()
	w := newWorld(t)
	ctx := t.Context()
	cold := storekit.Get[*fs.Store](t)(fs.New(t.TempDir()))
	state := storekit.Get[model.SourceIdentity](t)(w.db.RemoteCache().Source(ctx, w.loc.Key))
	unit := artapi.ArchiveRestoreUnit{
		WholeVersion: true,
		Destinations: []artapi.ArchiveRestoreDestination{{Repository: w.loc.Key, Incarnation: string(state.Repository), Rule: "original"}},
	}
	records := make([]model.ArchivedItem, 0, 2)
	for _, name := range []string{"file.bin", "manifest.json"} {
		info := blobtest.Put(ctx, t, cold, []byte(name))
		hashes := kernel.Checksums(info.Digests)
		_ = storekit.Get[blob.Blob](t)(w.db.ColdBlobs().Ref(ctx, blob.Blob{Checksums: hashes, Size: info.Size, Created: at}, 1))
		record := storekit.Get[model.ArchivedItem](t)(w.db.ArchivedItems().AddItem(ctx, model.ArchivedItem{
			Namespace: "ns", ExecutionID: 1, ArchivedAt: at, ColdBlobSHA256: hashes.SHA256,
			PackageType: string(w.loc.PackageType), PackageName: "restored-demo", PackageVersion: "1.0",
			Item:       model.Item{RepoKey: w.loc.Key, Path: "example/1.0", Name: name, Actual: hashes, Size: info.Size, Created: at},
			Properties: model.Properties{"source": {name}},
		}))
		unit.Files = append(unit.Files, artapi.ArchiveRestoreFile{ID: record.ID, SHA: record.ColdBlobSHA256, Size: record.Item.Size})
		records = append(records, record)
	}
	return w, cold, unit, records
}
