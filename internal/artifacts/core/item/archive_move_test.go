package item

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"testing"
	"time"

	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/generic"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
)

const (
	archiveLead = "sample/1/main.bin"
	archiveMeta = "sample/1/manifest.json"
	archiveKeep = "outside/also-main.bin"
)

func TestAccArchiveMove(t *testing.T) {
	t.Run("second file fails verification", func(t *testing.T) {
		w, dst, req, first, second := seedArchiveVersion(t)
		corrupt := &archiveOpenHook{Store: dst, sha: second.Actual.SHA256, hook: func(r io.ReadSeekCloser) io.ReadSeekCloser {
			storekit.Must(t, r.Close())
			return archiveTestReader{bytes.NewReader([]byte("PACKAGE METADATA"))}
		}}
		move := NewArchiveMover(w.db, w.svc, corrupt, nil)
		got, err := move.Move(t.Context(), req, false, archiveChecks(t, w))
		storekit.WantErr(t, err, blob.ErrDigestMismatch)
		storekit.Same(t, "failed result", artapi.ArchiveResult{}, got)
		assertArchiveUnpublished(t, w, req, first, second)
		move = NewArchiveMover(w.db, w.svc, dst, nil)
		got, err = move.Move(t.Context(), req, false, archiveChecks(t, w))
		storekit.Must(t, err)
		storekit.Same(t, "retry moved full version", int64(2), got.Files)
	})
	t.Run("overwrite during verification", func(t *testing.T) {
		w, dst, req, first, second := seedArchiveVersion(t)
		var replacement model.Item
		dst = &archiveOpenHook{Store: dst, sha: second.Actual.SHA256, hook: func(r io.ReadSeekCloser) io.ReadSeekCloser {
			replacement = storekit.Get[model.Item](t)(w.deploy(archiveMeta, "replacement", kernel.Checksums{}))
			return r
		}}
		got, err := NewArchiveMover(w.db, w.svc, dst, nil).Move(t.Context(), req, true, archiveChecks(t, w))
		storekit.WantErr(t, err, kernel.ErrConflict)
		storekit.Same(t, "conflict result", artapi.ArchiveResult{}, got)
		if replacement.Actual == second.Actual {
			t.Fatal("verification hook did not replace the file")
		}
		assertArchiveUnpublished(t, w, req, first, replacement)
	})
	t.Run("cold collection invalidates staged bytes", func(t *testing.T) {
		w, dst, req, first, second := seedArchiveVersion(t)
		cold := w.db.ColdBlobs()
		sha := second.Actual.SHA256
		coldStore := &archiveOpenHook{Store: dst, sha: sha, hook: func(r io.ReadSeekCloser) io.ReadSeekCloser {
			ctx := t.Context()
			_ = storekit.Get[blob.Blob](t)(cold.MarkDeleting(ctx, blob.Blob{Checksums: second.Actual, Size: second.Size}, at))
			storekit.Must(t, dst.Delete(ctx, sha))
			storekit.Must(t, cold.FinishDelete(ctx, sha, at.Add(time.Second)))
			return r
		}}
		move := NewArchiveMover(w.db, w.svc, coldStore, nil)
		got, err := move.Move(t.Context(), req, false, archiveChecks(t, w))
		storekit.WantErr(t, err, kernel.ErrConflict)
		storekit.Same(t, "collected result", artapi.ArchiveResult{}, got)
		assertArchiveUnpublished(t, w, req, first, second)
		tombstone := storekit.Get[blob.Blob](t)(cold.Get(t.Context(), sha))
		storekit.Same(t, "cold tombstone survived unpublished Ref", blob.BlobDeleted, tombstone.State)
	})
	t.Run("authority changed during verification", func(t *testing.T) {
		w, dst, req, first, second := seedArchiveVersion(t)
		revoked := false
		coldStore := &archiveOpenHook{Store: dst, sha: second.Actual.SHA256, hook: func(r io.ReadSeekCloser) io.ReadSeekCloser {
			revoked = true
			return r
		}}
		checks := archiveChecks(t, w)
		checks.Authorize = func(context.Context) error {
			if revoked {
				return kernel.ErrForbidden
			}
			return nil
		}
		move := NewArchiveMover(w.db, w.svc, coldStore, nil)
		got, err := move.Move(t.Context(), req, false, checks)
		storekit.WantErr(t, err, kernel.ErrForbidden)
		storekit.Same(t, "revoked result", artapi.ArchiveResult{}, got)
		assertArchiveUnpublished(t, w, req, first, second)
	})
	t.Run("progress failure rolls back publication", func(t *testing.T) {
		w, dst, req, first, second := seedArchiveVersion(t)
		failed := errors.New("lease lost")
		checks := archiveChecks(t, w)
		checks.Record = func(context.Context, artapi.ArchiveResult) error { return failed }
		got, err := NewArchiveMover(w.db, w.svc, dst, nil).Move(t.Context(), req, true, checks)
		storekit.WantErr(t, err, failed)
		storekit.Same(t, "rollback result", artapi.ArchiveResult{}, got)
		assertArchiveUnpublished(t, w, req, first, second)
	})
	t.Run("trash keeps the hot reference", func(t *testing.T) { testArchiveSuccess(t, false) })
	t.Run("skip trash releases only the removed reference", func(t *testing.T) { testArchiveSuccess(t, true) })
	t.Run("package collision retains the original cold files", func(t *testing.T) {
		w, dst, req, first, second := seedArchiveVersion(t)
		move := NewArchiveMover(w.db, w.svc, dst, nil)
		_ = storekit.Get[artapi.ArchiveResult](t)(move.Move(t.Context(), req, true, archiveChecks(t, w)))
		newLead := storekit.Get[model.Item](t)(w.deploy(archiveLead, "new first", kernel.Checksums{}))
		newMeta := storekit.Get[model.Item](t)(w.deploy(archiveMeta, "new second", kernel.Checksums{}))
		req.Version = linkArchiveVersion(t, w, newLead, newMeta)
		req.ExecutionID++
		got := storekit.Get[artapi.ArchiveResult](t)(move.Move(t.Context(), req, true, archiveChecks(t, w)))
		storekit.Same(t, "collision", artapi.ArchiveResult{Skipped: true}, got)
		archived := storekit.Pages(t, 1, func(p kernel.Page) ([]model.ArchivedItem, string, error) {
			return w.db.ArchivedItems().Items(t.Context(), port.ArchivedFilter{}, p)
		})
		if len(archived) != 2 || archived[0].Item.Actual != first.Actual || archived[1].Item.Actual != second.Actual {
			t.Fatalf("original archive was replaced: %v", archived)
		}
		for _, it := range []model.Item{newLead, newMeta} {
			storekit.Same(t, "collision preserves newer hot item", it.Actual,
				storekit.Get[model.Item](t)(w.db.Items().Get(t.Context(), w.loc.Key, false, it.FullPath())).Actual)
		}
	})
}

func seedArchiveVersion(t *testing.T) (*world, blob.Store, artapi.ArchiveRequest, model.Item, model.Item) {
	t.Helper()
	w := newWorld(t)
	ctx := t.Context()
	first := storekit.Get[model.Item](t)(w.deploy(archiveLead, "one", kernel.Checksums{}))
	second := storekit.Get[model.Item](t)(w.deploy(archiveMeta, "package metadata", kernel.Checksums{}))
	_ = storekit.Get[model.Item](t)(w.deploy(archiveKeep, "one", kernel.Checksums{}))
	storekit.Must(t, w.db.Items().SetProperties(ctx, first.ID, model.Properties{"tag": {"archivable"}}, at.Add(time.Minute)))
	storekit.Must(t, w.db.Items().RecordDownload(ctx, first.ID, port.Download{At: at.Add(time.Hour), By: "reader"}))
	version := linkArchiveVersion(t, w, first, second)
	dst := storekit.Get[*fs.Store](t)(fs.New(t.TempDir()))
	return w, dst, artapi.ArchiveRequest{
		Repository: w.loc.Key, Version: version, Namespace: "namespace", PolicyKey: "p1",
		ExecutionID: 10, Actor: "archiver", ExpiresAt: at.AddDate(0, 1, 0),
	}, first, second
}

func linkArchiveVersion(t *testing.T, w *world, items ...model.Item) *artapi.IndexVersion {
	t.Helper()
	ctx := t.Context()
	s := w.db.Packages()
	p := storekit.Get[model.Package](t)(s.Ensure(ctx, model.Package{RepoKey: w.loc.Key, Name: "sample", Type: w.loc.PackageType, Created: at}))
	v := storekit.Get[model.PackageVersion](t)(s.PutVersion(ctx, model.PackageVersion{PackageID: p.ID, Version: "1", Created: at}))
	for _, it := range items {
		storekit.Must(t, s.LinkFile(ctx, model.VersionFile{VersionID: v.ID, ItemID: it.ID}))
	}
	ref := artapi.IndexVersion{ID: v.ID, Version: v.Version, Package: artapi.IndexPackage{
		ID: p.ID, Name: p.Name,
		Repository: artapi.IndexRepository{Key: w.loc.Key, Class: w.loc.Class, PackageType: w.loc.PackageType},
	}}
	current := storekit.Get[artapi.IndexVersion](t)(s.(port.PackageIndexPages).IndexVersion(ctx, ref, 0))
	return &current
}

func archiveChecks(t *testing.T, w *world) artapi.ArchiveChecks {
	t.Helper()
	inTx := func(ctx context.Context) error {
		if !w.db.InTx(ctx) {
			return errors.New("archive hook ran outside transaction")
		}
		return nil
	}
	return artapi.ArchiveChecks{
		Authorize: inTx, Revalidate: inTx, Record: func(ctx context.Context, _ artapi.ArchiveResult) error {
			return inTx(ctx)
		},
	}
}

func assertArchiveUnpublished(t *testing.T, w *world, req artapi.ArchiveRequest, files ...model.Item) {
	t.Helper()
	ctx := t.Context()
	version := req.Version
	_ = storekit.Get[model.PackageVersion](t)(w.db.Packages().Version(ctx, version.Package.ID, version.Version))
	for _, it := range files {
		got := storekit.Get[model.Item](t)(w.db.Items().Get(ctx, w.loc.Key, false, it.FullPath()))
		storekit.Same(t, "hot item", it.Actual, got.Actual)
		cold := storekit.Get[[]model.ArchivedItem](t)(w.db.ArchivedItems().FindItems(ctx, w.loc.Key, it.FullPath()))
		if len(cold) != 0 {
			t.Fatalf("partial archive visible at %s", it.FullPath())
		}
		row, err := w.db.ColdBlobs().Get(ctx, it.Actual.SHA256)
		if !errors.Is(err, kernel.ErrNotFound) {
			storekit.Must(t, err)
			storekit.Same(t, "unpublished cold references", int64(0), row.Refs)
		}
	}
}

func testArchiveSuccess(t *testing.T, skipTrashcan bool) {
	t.Helper()
	w, dst, req, first, second := seedArchiveVersion(t)
	ctx := t.Context()
	items := w.db.Items()
	move := NewArchiveMover(w.db, w.svc, dst, nil)
	before := storekit.Get[model.Item](t)(items.GetByID(ctx, first.ID))
	props := storekit.Get[model.Properties](t)(items.Properties(ctx, first.ID))
	stats := storekit.Get[model.ItemStats](t)(items.Stats(ctx, first.ID))
	checks := archiveChecks(t, w)
	calls := 0
	record := checks.Record
	checks.Record = func(ctx context.Context, result artapi.ArchiveResult) error {
		calls++
		if err := record(ctx, result); err != nil {
			return fmt.Errorf("record archive test progress: %w", err)
		}
		return nil
	}
	result := storekit.Get[artapi.ArchiveResult](t)(move.Move(ctx, req, skipTrashcan, checks))
	storekit.Same(t, "moved", artapi.ArchiveResult{Files: 2, Bytes: first.Size + second.Size}, result)
	_, err := w.db.Packages().Version(ctx, req.Version.Package.ID, req.Version.Version)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	for _, it := range []model.Item{first, second} {
		_, err := items.Get(ctx, w.loc.Key, false, it.FullPath())
		storekit.WantErr(t, err, kernel.ErrNotFound)
		row := storekit.Get[blob.Blob](t)(w.db.ColdBlobs().Get(ctx, it.Actual.SHA256))
		storekit.Same(t, "cold refs", int64(1), row.Refs)
	}
	found := storekit.Get[[]model.ArchivedItem](t)(w.db.ArchivedItems().FindItems(ctx, w.loc.Key, archiveLead))
	if len(found) != 1 {
		t.Fatalf("archived lead records = %d", len(found))
	}
	storekit.Same(t, "full archive metadata", model.ArchivedItem{
		ID: found[0].ID, Namespace: req.Namespace, Project: &model.ArchivedProject{}, Item: before, Properties: props, Stats: stats,
		PackageType: string(w.loc.PackageType), PackageName: req.Version.Package.Name, PackageVersion: req.Version.Version,
		PolicyKey: req.PolicyKey, ExecutionID: req.ExecutionID, ArchivedAt: at, ExpiresAt: req.ExpiresAt, ColdBlobSHA256: first.Actual.SHA256,
		ManifestName: fmt.Sprintf("sample-1-%d.json", at.UnixMilli()),
	}, found[0])
	rows := storekit.Get[[]model.TrashEntry](t)(w.db.Trash().Find(ctx, w.loc.Key, archiveLead))
	refs, trash := int64(2), 1
	if skipTrashcan {
		refs, trash = 1, 0
	}
	storekit.Same(t, "trash entries", trash, len(rows))
	storekit.Same(t, "shared digest hot references", refs, w.refs(first.Actual.SHA256))
	r, _, err := w.svc.Blobs.Open(ctx, first.Actual.SHA256)
	storekit.Must(t, err)
	defer func() { _ = r.Close() }()
	storekit.Same(t, "shared digest bytes", []byte("one"), storekit.Get[[]byte](t)(io.ReadAll(r)))
	storekit.Same(t, "shared hot item", first.Actual, storekit.Get[model.Item](t)(items.Get(ctx, w.loc.Key, false, archiveKeep)).Actual)
	replay := storekit.Get[artapi.ArchiveResult](t)(move.Move(ctx, req, skipTrashcan, checks))
	storekit.Same(t, "replay", artapi.ArchiveResult{Skipped: true}, replay)
	storekit.Same(t, "one progress callback", 1, calls)
}

func TestAccArchiveMoveLeavesUnselectedSidecar(t *testing.T) {
	w, dst, req, _, _ := seedArchiveVersion(t)
	var hooked []string
	w.svc.Formats = func(repo.PackageType) format.Handler { return archiveSidecarFormat{hooked: &hooked} }
	sidecar := storekit.Get[model.Item](t)(w.deploy(archiveLead+".sidecar", "companion", kernel.Checksums{}))
	result := storekit.Get[artapi.ArchiveResult](t)(
		NewArchiveMover(w.db, w.svc, dst, nil).Move(t.Context(), req, true, archiveChecks(t, w)),
	)
	storekit.Same(t, "only linked files moved", int64(2), result.Files)
	storekit.Same(t, "exact files refreshed metadata", []string{archiveLead, archiveMeta}, hooked)
	storekit.Same(t, "unselected sidecar stays hot", sidecar.Actual,
		storekit.Get[model.Item](t)(w.db.Items().Get(t.Context(), w.loc.Key, false, sidecar.FullPath())).Actual)
	copies := storekit.Get[[]model.ArchivedItem](t)(w.db.ArchivedItems().FindItems(t.Context(), w.loc.Key, sidecar.FullPath()))
	storekit.Same(t, "unselected sidecar stayed outside archive", 0, len(copies))
}

type archiveSidecarFormat struct {
	generic.Handler
	hooked *[]string
}

func (archiveSidecarFormat) Deleting(context.Context, format.Env, repo.Config, model.Item) error {
	return errors.New("normal delete hook called during archive")
}

func (h archiveSidecarFormat) ArchiveDeleting(_ context.Context, env format.Env, _ repo.Config, it model.Item) error {
	if env.Blobs != nil || env.Remove != nil {
		return errors.New("archive metadata hook received content capabilities")
	}
	*h.hooked = append(*h.hooked, it.FullPath())
	return nil
}

func (archiveSidecarFormat) Sidecars(_ repo.Config, path string) []string {
	return []string{path + ".sidecar"}
}

func TestAccArchiveFederatedItemIsLocal(t *testing.T) {
	w, feed := feedWorld(t)
	w.loc.Class = repo.Federated
	ctx := t.Context()
	storekit.Must(t, w.db.Repos().Update(ctx, w.loc))
	it := storekit.Get[model.Item](t)(w.deploy(archiveLead, "federated bytes", kernel.Checksums{}))
	peer := newWorld(t)
	_ = storekit.Get[model.Item](t)(peer.deploy(archiveLead, "federated bytes", kernel.Checksums{}))
	wantHeard(t, feed, "put "+archiveLead)
	dst := storekit.Get[*fs.Store](t)(fs.New(t.TempDir()))
	req := artapi.ArchiveRequest{
		Repository: w.loc.Key, Item: &artapi.ArchiveItemRef{ID: it.ID, Path: it.FullPath(), SHA256: it.Actual.SHA256, Updated: it.Updated},
		Namespace: "namespace", PolicyKey: "policy", ExecutionID: 1,
	}
	move := NewArchiveMover(w.db, w.svc, dst, nil)
	result := storekit.Get[artapi.ArchiveResult](t)(move.Move(ctx, req, true, archiveChecks(t, w)))
	storekit.Same(t, "local move count", int64(1), result.Files)
	wantHeard(t, feed)
	_, err := w.db.Items().Get(ctx, w.loc.Key, false, archiveLead)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	storekit.Same(t, "peer still serves the file", it.Actual,
		storekit.Get[model.Item](t)(peer.db.Items().Get(ctx, peer.loc.Key, false, archiveLead)).Actual)
}

type archiveOpenHook struct {
	blob.Store
	sha  string
	hook func(io.ReadSeekCloser) io.ReadSeekCloser
}

func (b *archiveOpenHook) Open(ctx context.Context, sha string) (io.ReadSeekCloser, blob.Info, error) {
	r, info, err := b.Store.Open(ctx, sha)
	if err != nil {
		return nil, blob.Info{}, fmt.Errorf("test cold store: %w", err)
	}
	if sha == b.sha {
		r = b.hook(r)
	}
	return r, info, nil
}

type archiveTestReader struct{ *bytes.Reader }

func (archiveTestReader) Close() error { return nil }

func TestAccArchiveSingleFileUpdatesPackageMembership(t *testing.T) {
	t.Run("remaining file determines Debian version date", func(t *testing.T) {
		w, req, keep := archiveIndexedFile(t, repo.Debian)
		ctx := t.Context()
		p := storekit.Get[model.Package](t)(w.db.Packages().Find(ctx, w.loc.Key, "sample"))
		before := storekit.Get[model.PackageVersion](t)(w.db.Packages().Version(ctx, p.ID, "1"))
		storekit.Same(t, "initial date", at, before.Created)
		dst := storekit.Get[*fs.Store](t)(fs.New(t.TempDir()))
		_ = storekit.Get[artapi.ArchiveResult](t)(
			NewArchiveMover(w.db, w.svc, dst, nil).Move(ctx, req, true, archiveChecks(t, w)),
		)
		after := storekit.Get[model.PackageVersion](t)(w.db.Packages().Version(ctx, p.ID, "1"))
		storekit.Same(t, "remaining file date", keep.Created, after.Created)
		storekit.Same(t, "remaining linked file", []int64{keep.ID}, storekit.Get[[]int64](t)(w.db.Packages().Files(ctx, after.ID)))
	})
	t.Run("shared Nix file withdraws both incomplete versions", func(t *testing.T) {
		w, req, keep := archiveIndexedFile(t, repo.Nix)
		ctx := t.Context()
		index := w.db.Packages()
		p := storekit.Get[model.Package](t)(index.Ensure(ctx, model.Package{RepoKey: w.loc.Key, Name: "second", Type: repo.Nix, Created: at}))
		version := storekit.Get[model.PackageVersion](t)(index.PutVersion(ctx, model.PackageVersion{PackageID: p.ID, Version: "2", Created: at}))
		storekit.Must(t, index.LinkFile(ctx, model.VersionFile{VersionID: version.ID, ItemID: req.Item.ID}))
		storekit.Must(t, index.LinkFile(ctx, model.VersionFile{VersionID: version.ID, ItemID: keep.ID}))
		dst := storekit.Get[*fs.Store](t)(fs.New(t.TempDir()))
		_ = storekit.Get[artapi.ArchiveResult](t)(
			NewArchiveMover(w.db, w.svc, dst, nil).Move(ctx, req, false, archiveChecks(t, w)),
		)
		for _, pkg := range []string{"sample", "second"} {
			_, err := index.Find(ctx, w.loc.Key, pkg)
			storekit.WantErr(t, err, kernel.ErrNotFound)
		}
		got := storekit.Get[model.Item](t)(w.db.Items().Get(ctx, w.loc.Key, false, keep.FullPath()))
		storekit.Same(t, "unselected file remains hot", keep.Actual, got.Actual)
	})
}

func archiveIndexedFile(t *testing.T, kind repo.PackageType) (*world, artapi.ArchiveRequest, model.Item) {
	t.Helper()
	w := newWorld(t)
	w.loc.PackageType = kind
	storekit.Must(t, w.db.Repos().Update(t.Context(), w.loc))
	old := storekit.Get[model.Item](t)(w.deploy(archiveLead, "early file", kernel.Checksums{}))
	w.svc.Now = func() time.Time { return at.Add(time.Hour) }
	keep := storekit.Get[model.Item](t)(w.deploy(archiveMeta, "later file", kernel.Checksums{}))
	_ = linkArchiveVersion(t, w, old, keep)
	return w, artapi.ArchiveRequest{
		Repository: w.loc.Key, Item: &artapi.ArchiveItemRef{ID: old.ID, Path: old.FullPath(), SHA256: old.Actual.SHA256, Updated: old.Updated},
		Namespace: "namespace", PolicyKey: "policy", ExecutionID: 1,
	}, keep
}

// TestAccArchiveMoveNamesUniqueManifests checks the Smart Archiving manifest
// name: the last package name segment, the version and the archive time, and
// on a clash in the namespace the archive time of every file moves on 1 ms.
func TestAccArchiveMoveNamesUniqueManifests(t *testing.T) {
	w, dst, req, _, _ := seedArchiveVersion(t)
	ctx := t.Context()
	taken := fmt.Sprintf("sample-1-%d.json", at.UnixMilli())
	_ = storekit.Get[model.ArchivedItem](t)(w.db.ArchivedItems().AddItem(ctx, model.ArchivedItem{
		Namespace: req.Namespace, ArchivedAt: at, ManifestName: taken,
		Item:        model.Item{RepoKey: "elsewhere", Path: "scope/sample", Name: "x.tgz", Created: at},
		PackageType: "npm", PackageName: "@scope/sample", PackageVersion: "1",
	}))
	_ = storekit.Get[artapi.ArchiveResult](t)(NewArchiveMover(w.db, w.svc, dst, nil).Move(ctx, req, true, archiveChecks(t, w)))
	archived := storekit.Pages(t, 10, func(p kernel.Page) ([]model.ArchivedItem, string, error) {
		return w.db.ArchivedItems().Items(ctx, port.ArchivedFilter{ExecutionID: req.ExecutionID}, p)
	})
	shifted := at.Add(time.Millisecond)
	var names []string
	for _, record := range archived {
		storekit.Same(t, "archive time follows the free name", shifted, record.ArchivedAt)
		if record.ManifestName != "" {
			names = append(names, record.ManifestName)
		}
	}
	storekit.Same(t, "one manifest per version", []string{fmt.Sprintf("sample-1-%d.json", shifted.UnixMilli())}, names)
	_, err := w.db.ArchivedItems().AddItem(ctx, model.ArchivedItem{
		Namespace: req.Namespace, ArchivedAt: at, ManifestName: taken,
		Item: model.Item{RepoKey: "elsewhere", Path: "again", Name: "y.tgz", Created: at},
	})
	storekit.WantErr(t, err, kernel.ErrConflict)
}
