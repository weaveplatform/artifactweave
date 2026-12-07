package item

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"time"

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

	t.Run("worker refusal of one file restores nothing", func(t *testing.T) {
		w, archived, unit, records := archivedRestoreUnit(t)
		gate := &refusePath{
			fakeGate: &fakeGate{decide: map[string]artapi.GateDecision{artapi.ActionBeforeCreate: {}}},
			path:     records[1].Item.FullPath(),
		}
		w.svc.Gate = gate
		completed := 0
		err := NewArchiveRestorer(w.db, w.svc, archived, nil).
			RestoreArchiveUnit(t.Context(), unit, archiveRestoreProgress(w, &completed))
		var refusal *artapi.GateRefusal
		if !errors.As(err, &refusal) || refusal.Action != artapi.ActionBeforeCreate {
			t.Fatalf("restore: %v", err)
		}
		for _, call := range gate.calls {
			if call.Principal.Name == "" {
				t.Fatalf("asked without the requesting user: %+v", call)
			}
		}
		storekit.Same(t, "refused unit did not advance progress", 0, completed)
		assertArchiveRestoreUnpublished(t, w, records)
	})

	t.Run("corrupt second cold read publishes nothing and retries", func(t *testing.T) {
		w, archived, unit, records := archivedRestoreUnit(t)
		ctx := t.Context()
		second := records[1]
		corrupt := &archiveOpenHook{Store: archived, sha: second.ColdBlobSHA256, hook: func(reader io.ReadSeekCloser) io.ReadSeekCloser {
			storekit.Must(t, reader.Close())
			body := []byte(second.Item.Name)
			body[0] ^= 1
			return archiveTestReader{bytes.NewReader(body)}
		}}
		completed := 0
		checks := archiveRestoreProgress(w, &completed)
		err := NewArchiveRestorer(w.db, w.svc, corrupt, nil).RestoreArchiveUnit(ctx, unit, checks)
		storekit.WantErr(t, err, blob.ErrDigestMismatch)
		storekit.Same(t, "first file was staged", true,
			storekit.Get[bool](t)(w.svc.Blobs.Exists(ctx, records[0].ColdBlobSHA256)))
		storekit.Same(t, "corrupt bytes were not committed", false,
			storekit.Get[bool](t)(w.svc.Blobs.Exists(ctx, second.ColdBlobSHA256)))
		storekit.Same(t, "failed unit did not advance progress", 0, completed)
		assertArchiveRestoreUnpublished(t, w, records)
		assertArchiveRestoreRetry(t, w, archived, unit, records, checks)
		storekit.Same(t, "successful retry advanced progress once", 1, completed)
	})

	t.Run("hot collection after first file staging rolls back the package", func(t *testing.T) {
		w, archived, unit, records := archivedRestoreUnit(t)
		ctx := t.Context()
		first := records[0]
		hot, sha := w.db.Blobs(), first.ColdBlobSHA256
		marker := at.Add(time.Second)
		src := &archiveOpenHook{Store: archived, sha: records[1].ColdBlobSHA256, hook: func(reader io.ReadSeekCloser) io.ReadSeekCloser {
			storekit.Same(t, "collector sees staged warm bytes", true, storekit.Get[bool](t)(w.svc.Blobs.Exists(ctx, sha)))
			_ = storekit.Get[blob.Blob](t)(hot.MarkDeleting(ctx, blob.Blob{Checksums: first.Item.Actual, Size: first.Item.Size}, at))
			storekit.Must(t, w.svc.Blobs.Delete(ctx, sha))
			storekit.Must(t, hot.FinishDelete(ctx, sha, marker))
			return reader
		}}
		completed := 0
		checks := archiveRestoreProgress(w, &completed)
		err := NewArchiveRestorer(w.db, w.svc, src, nil).RestoreArchiveUnit(ctx, unit, checks)
		storekit.WantErr(t, err, ErrCollected)
		storekit.Same(t, "stale unit did not advance progress", 0, completed)
		storekit.Same(t, "second file was staged before publication failed", true,
			storekit.Get[bool](t)(w.svc.Blobs.Exists(ctx, records[1].ColdBlobSHA256)))
		deleted := storekit.Get[blob.Blob](t)(hot.Get(ctx, sha))
		storekit.Same(t, "collection tombstone survived rollback", blob.BlobDeleted, deleted.State)
		storekit.Same(t, "collection marker survived rollback", marker, deleted.Deleted)
		assertArchiveRestoreUnpublished(t, w, records)

		assertArchiveRestoreRetry(t, w, archived, unit, records, checks)
		storekit.Same(t, "verified retry advanced progress once", 1, completed)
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

func archiveRestoreProgress(w *world, completed *int) artapi.ArchiveRestoreChecks {
	return artapi.ArchiveRestoreChecks{
		Authorize: restoreAdmin,
		Record: func(ctx context.Context, _ artapi.ArchiveRestoreDestination) error {
			w.db.AfterCommit(ctx, func() { *completed += 1 })
			return nil
		},
	}
}

func assertArchiveRestoreUnpublished(t *testing.T, w *world, records []model.ArchivedItem) {
	t.Helper()
	ctx := t.Context()
	_, err := w.db.Packages().Find(ctx, w.loc.Key, records[0].PackageName)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	_, err = w.db.Items().Get(ctx, w.loc.Key, false, records[0].Item.Path)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	for _, record := range records {
		_, err := w.db.Items().Get(ctx, w.loc.Key, false, record.Item.FullPath())
		storekit.WantErr(t, err, kernel.ErrNotFound)
		hot, err := w.db.Blobs().Get(ctx, record.ColdBlobSHA256)
		if err == nil {
			storekit.Same(t, "unpublished file has no warm reference", int64(0), hot.Refs)
		} else {
			storekit.WantErr(t, err, kernel.ErrNotFound)
		}
		_ = storekit.Get[model.ArchivedItem](t)(w.db.ArchivedItems().Item(ctx, record.ID))
		cold := storekit.Get[blob.Blob](t)(w.db.ColdBlobs().Get(ctx, record.ColdBlobSHA256))
		storekit.Same(t, "failed restore preserved cold reference", int64(1), cold.Refs)
	}
}

func assertArchiveRestoreRetry(
	t *testing.T, w *world, archived blob.Store, unit artapi.ArchiveRestoreUnit,
	records []model.ArchivedItem, checks artapi.ArchiveRestoreChecks,
) {
	t.Helper()
	ctx := t.Context()
	storekit.Must(t, NewArchiveRestorer(w.db, w.svc, archived, nil).RestoreArchiveUnit(ctx, unit, checks))
	pkg := storekit.Get[model.Package](t)(w.db.Packages().Find(ctx, w.loc.Key, records[0].PackageName))
	version := storekit.Get[model.PackageVersion](t)(w.db.Packages().Version(ctx, pkg.ID, records[0].PackageVersion))
	members := make([]int64, 0, len(records))
	for _, record := range records {
		got := storekit.Get[model.Item](t)(w.db.Items().Get(ctx, w.loc.Key, false, record.Item.FullPath()))
		members = append(members, got.ID)
		rc, _, err := w.svc.Blobs.Open(ctx, got.Actual.SHA256)
		storekit.Must(t, err)
		raw := storekit.Get[[]byte](t)(io.ReadAll(rc))
		storekit.Must(t, rc.Close())
		storekit.Same(t, "retry restored the original bytes", record.Item.Name, string(raw))
	}
	storekit.Same(t, "retry published all package files", members, storekit.Get[[]int64](t)(w.db.Packages().Files(ctx, version.ID)))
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
