package pkgindex

import (
	"context"
	"errors"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// fileIndexStore is the store with one of its item and package reads
// failing.
type fileIndexStore struct {
	*inmem.Store
	fail string
}

func (s fileIndexStore) Items() port.ItemStore { return fileIndexItems{s.Store.Items(), s.fail} }

func (s fileIndexStore) Packages() port.PackageStore {
	return fileIndexPackages{s.Store.Packages(), s.Store.Packages().(port.PackageIndexPages), s.fail}
}

type fileIndexItems struct {
	port.ItemStore
	fail string
}

func (i fileIndexItems) Get(ctx context.Context, key string, cached bool, full string) (model.Item, error) {
	if i.fail == "item" {
		return model.Item{}, errBoom
	}
	return i.ItemStore.Get(ctx, key, cached, full)
}

type fileIndexPackages struct {
	port.PackageStore
	port.PackageIndexPages
	fail string
}

func (p fileIndexPackages) VersionsOf(ctx context.Context, id int64) ([]model.PackageVersion, error) {
	if p.fail == "links" {
		return nil, errBoom
	}
	return p.PackageStore.VersionsOf(ctx, id)
}

func (p fileIndexPackages) Get(ctx context.Context, id int64) (model.Package, error) {
	if p.fail == "package" {
		return model.Package{}, errBoom
	}
	return p.PackageStore.Get(ctx, id)
}

// TestUnitVersionsOfFile: a file gives the versions it is linked to, each
// with its package, in version ID order; a path with no file, a folder and
// a file of no package give none; and a store that cannot answer fails the
// read instead of answering none.
func TestUnitVersionsOfFile(t *testing.T) {
	ctx := t.Context()
	db, v := indexReadFixture(t)
	reader := NewReader(db, nil)

	got, err := reader.VersionsOfFile(ctx, "packages", "/one.pkg")
	if err != nil || len(got) != 1 || got[0].ID != v.ID || got[0].Version != "1" ||
		got[0].Package.ID != v.Package.ID || got[0].Package.Name != "widget" ||
		got[0].Package.Repository.Key != "packages" || got[0].Package.Repository.PackageType != repo.NPM {
		t.Fatalf("versions of one.pkg = %+v, %v", got, err)
	}

	other, err := db.Packages().Ensure(ctx, model.Package{RepoKey: "packages", Type: repo.NPM, Name: "gadget"})
	if err != nil {
		t.Fatal(err)
	}
	it, err := db.Items().Get(ctx, "packages", false, "one.pkg")
	if err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"7", "8"} {
		pv, err := db.Packages().PutVersion(ctx, model.PackageVersion{PackageID: other.ID, Version: version})
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Packages().LinkFile(ctx, model.VersionFile{VersionID: pv.ID, ItemID: it.ID}); err != nil {
			t.Fatal(err)
		}
	}
	got, err = reader.VersionsOfFile(ctx, "packages", "one.pkg")
	if err != nil || len(got) != 3 {
		t.Fatalf("versions of a shared file = %+v, %v", got, err)
	}
	for i, want := range []struct{ name, version string }{{"widget", "1"}, {"gadget", "7"}, {"gadget", "8"}} {
		if got[i].Package.Name != want.name || got[i].Version != want.version || i > 0 && got[i].ID <= got[i-1].ID {
			t.Errorf("version %d = %s %s (id %d), want %s %s in id order",
				i, got[i].Package.Name, got[i].Version, got[i].ID, want.name, want.version)
		}
	}

	if _, err := db.Items().Put(ctx, model.Item{RepoKey: "packages", Name: "folder", Folder: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Items().Put(ctx, model.Item{RepoKey: "packages", Name: "loose.txt"}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"none.pkg", "folder", "loose.txt"} {
		if got, err := reader.VersionsOfFile(ctx, "packages", path); err != nil || len(got) != 0 {
			t.Errorf("versions of %s = %+v, %v; want none", path, got, err)
		}
	}
	if _, err := reader.VersionsOfFile(ctx, "nowhere", "one.pkg"); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("versions in an unknown repository: %v, want kernel.ErrNotFound", err)
	}

	for name, source := range map[string]IndexStore{
		"absent store":           nil,
		"unbounded repositories": indexReadStore{IndexStore: db, repositories: repositoryWithoutIndex{db.Repos()}, packages: db.Packages()},
		// indexReadStore has the two stores of IndexStore and no items.
		"no item reads": indexReadStore{IndexStore: db, repositories: db.Repos(), packages: db.Packages()},
	} {
		if got, err := NewReader(source, nil).VersionsOfFile(ctx, "packages", "one.pkg"); !errors.Is(err, kernel.ErrStore) || got != nil {
			t.Errorf("%s: %+v, %v; want kernel.ErrStore", name, got, err)
		}
	}
	for _, fail := range []string{"item", "links", "package"} {
		got, err := NewReader(fileIndexStore{db, fail}, nil).VersionsOfFile(ctx, "packages", "one.pkg")
		if !errors.Is(err, errBoom) || got != nil {
			t.Errorf("failing %s read: %+v, %v; want the store's error and no version", fail, got, err)
		}
	}
}

// TestUnitVersionsOfCachedFile: a remote repository's file is the one its
// cache holds, not one of the same path outside it.
func TestUnitVersionsOfCachedFile(t *testing.T) {
	ctx, db := t.Context(), inmem.New()
	if err := db.Repos().Create(ctx, *repo.Defaults(&repo.Config{
		Key: "up", Class: repo.Remote, PackageType: repo.NPM, URL: "https://upstream.invalid/",
	})); err != nil {
		t.Fatal(err)
	}
	p, err := db.Packages().Ensure(ctx, model.Package{RepoKey: "up", Type: repo.NPM, Name: "widget"})
	if err != nil {
		t.Fatal(err)
	}
	v, err := db.Packages().PutVersion(ctx, model.PackageVersion{PackageID: p.ID, Version: "1"})
	if err != nil {
		t.Fatal(err)
	}
	it, err := db.Items().Put(ctx, model.Item{RepoKey: "up", Cached: true, Name: "one.pkg"})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Packages().LinkFile(ctx, model.VersionFile{VersionID: v.ID, ItemID: it.ID}); err != nil {
		t.Fatal(err)
	}
	got, err := NewReader(db, nil).VersionsOfFile(ctx, "up", "one.pkg")
	if err != nil || len(got) != 1 || got[0].Package.Name != "widget" || got[0].Version != "1" {
		t.Errorf("versions of a cached file = %+v, %v", got, err)
	}
}
