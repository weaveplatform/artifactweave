package npm_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/aql"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/npm"
)

var errFault = errors.New("store fault")

// faults says which store methods fail: each armed method lets its count
// of calls through, then fails every call after.
type faults struct {
	pass map[string]int
}

func (f *faults) fail(method string) bool {
	n, ok := f.pass[method]
	if !ok {
		return false
	}
	if n > 0 {
		f.pass[method] = n - 1
		return false
	}
	return true
}

// faulty fails the package and item store methods its faults arm and
// delegates the rest, transactions included.
type faulty struct {
	item.Store
	f *faults
}

func (f *faulty) Packages() port.PackageStore { return faultyPackages{f.Store.Packages(), f.f} }

func (f *faulty) Items() port.ItemStore { return faultyItems{f.Store.Items(), f.f} }

func (f *faulty) Repos() port.RepoStore { return faultyRepos{f.Store.Repos(), f.f} }

type faultyRepos struct {
	port.RepoStore
	f *faults
}

//nolint:wrapcheck // test double
func (r faultyRepos) Get(ctx context.Context, key string) (repo.Config, error) {
	if r.f.fail("Get") {
		return repo.Config{}, errFault
	}
	return r.RepoStore.Get(ctx, key)
}

type faultyPackages struct {
	port.PackageStore
	f *faults
}

//nolint:wrapcheck // test double
func (p faultyPackages) Ensure(ctx context.Context, v model.Package) (model.Package, error) {
	if p.f.fail("Ensure") {
		return model.Package{}, errFault
	}
	return p.PackageStore.Ensure(ctx, v)
}

//nolint:wrapcheck // test double
func (p faultyPackages) Versions(ctx context.Context, id int64) ([]model.PackageVersion, error) {
	if p.f.fail("Versions") {
		return nil, errFault
	}
	return p.PackageStore.Versions(ctx, id)
}

//nolint:wrapcheck // test double
func (p faultyPackages) VersionOf(ctx context.Context, id int64) (model.PackageVersion, error) {
	if p.f.fail("VersionOf") {
		return model.PackageVersion{}, errFault
	}
	return p.PackageStore.VersionOf(ctx, id)
}

//nolint:wrapcheck // test double
func (p faultyPackages) Version(
	ctx context.Context, id int64, version string,
) (model.PackageVersion, error) {
	if p.f.fail("Version") {
		return model.PackageVersion{}, errFault
	}
	return p.PackageStore.Version(ctx, id, version)
}

//nolint:wrapcheck // test double
func (p faultyPackages) Find(ctx context.Context, key, name string) (model.Package, error) {
	if p.f.fail("Find") {
		return model.Package{}, errFault
	}
	return p.PackageStore.Find(ctx, key, name)
}

//nolint:wrapcheck // test double
func (p faultyPackages) PutVersion(
	ctx context.Context, v model.PackageVersion,
) (model.PackageVersion, error) {
	if p.f.fail("PutVersion") {
		return model.PackageVersion{}, errFault
	}
	return p.PackageStore.PutVersion(ctx, v)
}

//nolint:wrapcheck // test double
func (p faultyPackages) DeleteVersion(ctx context.Context, id int64) error {
	if p.f.fail("DeleteVersion") {
		return errFault
	}
	return p.PackageStore.DeleteVersion(ctx, id)
}

//nolint:wrapcheck // test double
func (p faultyPackages) Delete(ctx context.Context, id int64) error {
	if p.f.fail("Delete") {
		return errFault
	}
	return p.PackageStore.Delete(ctx, id)
}

//nolint:wrapcheck // test double
func (p faultyPackages) Files(ctx context.Context, id int64) ([]int64, error) {
	if p.f.fail("Files") {
		return nil, errFault
	}
	return p.PackageStore.Files(ctx, id)
}

type faultyItems struct {
	port.ItemStore
	f *faults
}

//nolint:wrapcheck // test double
func (i faultyItems) Get(
	ctx context.Context,
	key string,
	cached bool,
	p string,
) (model.Item, error) {
	if i.f.fail("ItemGet") || i.f.fail("ItemGet:"+p) {
		return model.Item{}, errFault
	}
	return i.ItemStore.Get(ctx, key, cached, p)
}

//nolint:wrapcheck // test double
func (i faultyItems) Properties(ctx context.Context, id int64) (model.Properties, error) {
	if i.f.fail("Properties") {
		return nil, errFault
	}
	return i.ItemStore.Properties(ctx, id)
}

//nolint:wrapcheck // test double
func (i faultyItems) PatchProperties(
	ctx context.Context, id int64, set model.Properties, remove []string, at time.Time,
) error {
	if i.f.fail("PatchProperties") {
		return errFault
	}
	return i.ItemStore.PatchProperties(ctx, id, set, remove, at)
}

//nolint:wrapcheck // test double
func (i faultyItems) Search(ctx context.Context, q *aql.Query, o aql.Options) ([]aql.Hit, error) {
	if i.f.fail("Search") {
		return nil, errFault
	}
	return i.ItemStore.Search(ctx, q, o)
}

// Every store failure the format meets fails the write it runs in, so the
// write rolls back rather than leaving the index behind the tree.
func TestUnitStoreFaults(t *testing.T) {
	p1, p2 := "left-pad/-/left-pad-1.0.0.tgz", "left-pad/-/left-pad-2.0.0.tgz"
	type setup func(w *world)
	two := func(w *world) {
		w.deploy(
			p1,
			pkg("left-pad", "1.0.0", ""),
			model.Properties{npm.PropDistTag: {"beta", "rc"}},
		)
		w.deploy(p2, pkg("left-pad", "2.0.0", ""), nil)
	}
	one := func(w *world) { w.deploy(p1, pkg("left-pad", "1.0.0", ""), nil) }
	attested := func(w *world) {
		one(w)
		if err := attest(w); err != nil {
			w.t.Fatal(err)
		}
	}
	// pass counts the calls the item service makes itself before the
	// format's: an annotation writes its own properties first.
	for _, c := range []struct {
		name  string
		fail  string
		pass  int
		setup setup
		run   func(w *world) error
	}{
		{"deploy reads properties", "Properties", 0, nil, deployOne},
		{"deploy sets properties", "PatchProperties", 0, nil, deployOne},
		{"deploy creates the package", "Ensure", 0, nil, deployOne},
		{"deploy finds the old version", "VersionOf", 0, one, overwriteGarbage},
		{"overwrite drops the version", "DeleteVersion", 0, one, overwriteGarbage},
		{"overwrite reads what is left", "Versions", 0, one, overwriteGarbage},
		{"overwrite drops the package", "Delete", 0, one, overwriteGarbage},
		{"annotate finds the version", "VersionOf", 0, one, tag},
		{"annotate reads the versions", "Versions", 0, two, tag},
		{"annotate reads the files", "Files", 0, two, tag},
		{"annotate drops tags", "PatchProperties", 1, two, tag},
		{"annotate keeps other tags", "PatchProperties", 1, two, tagBeta},
		{"annotate reads the tags it drops", "Properties", 0, two, tag},
		{"annotate reads properties", "Properties", 0, one, tag},
		{"annotate updates the version", "PutVersion", 0, one, tag},
		{"reindex lists tarballs", "Search", 0, one, reindex},
		{"reindex lists bundles", "Search", 1, one, reindex},
		{"reindex lists tarballs again", "Search", 2, one, reindex},
		{"reindex lists bundles again", "Search", 3, one, reindex},
		{"reindex finds the package to settle", "Find", 0, one, reindex},
		{"deploy finds the version", "Version", 0, nil, deployOne},
		{"deploy reads the versions for latest", "Versions", 0, nil, deployOne},
		{"deploy reads latest's file", "Files", 1, nil, deployOne},
		{"deploy reads latest's properties", "Properties", 1, nil, deployOne},
		{"deploy tags latest", "PatchProperties", 1, nil, deployOne},
		{"deploy refreshes latest's version", "PutVersion", 0, nil, deployOne},
		{"overwrite settles latest", "Versions", 1, two, overwriteGarbage},
		{"annotate settles latest", "Versions", 0, one, deprecate},
		{"delete finds the package", "Find", 0, two, deleteOne},
		{
			"deploy reads the bundle beside it",
			"ItemGet:" + npm.AttestationPath("left-pad", "1.0.0"),
			0, nil, deployOne,
		},
		{"attest reads the tarball", "ItemGet:" + p1, 0, one, attest},
		{"attest finds the version", "VersionOf", 0, one, attest},
		{"attest updates the version", "PutVersion", 0, one, attest},
		{"delete a bundle finds the version", "VersionOf", 0, attested, deleteBundle},
		{"delete a bundle updates the version", "PutVersion", 0, attested, deleteBundle},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := &faults{pass: map[string]int{}}
			w := newWorldOn(t, &faulty{Store: inmem.New(), f: f})
			if c.setup != nil {
				c.setup(w)
			}
			f.pass[c.fail] = c.pass
			if err := c.run(w); !errors.Is(err, errFault) {
				t.Fatalf("%v", err)
			}
		})
	}
}

func deployOne(w *world) error {
	_, err := w.tryDeploy("left-pad/-/left-pad-1.0.0.tgz", pkg("left-pad", "1.0.0", ""), nil)
	return err
}

func deleteOne(w *world) error {
	_, err := w.items.Delete(w.ctx, item.Target{Repo: w.c, Path: "left-pad/-/left-pad-1.0.0.tgz"},
		"tester")
	return err //nolint:wrapcheck // test helper
}

// attest stores the bundle of 1.0.0 beside its tarball.
func attest(w *world) error {
	_, err := w.tryDeploy(npm.AttestationPath("left-pad", "1.0.0"),
		bundleOf("left-pad", "1.0.0", pkg("left-pad", "1.0.0", "")), nil)
	return err
}

func deleteBundle(w *world) error {
	_, err := w.items.Delete(w.ctx, item.Target{
		Repo: w.c, Path: npm.AttestationPath("left-pad", "1.0.0"),
	}, "tester")
	return err //nolint:wrapcheck // test helper
}

func deprecate(w *world) error {
	return annotateErr(w, "left-pad/-/left-pad-1.0.0.tgz",
		model.Properties{npm.PropDeprecated: {"old"}})
}

func overwriteGarbage(w *world) error {
	_, err := w.tryDeploy("left-pad/-/left-pad-1.0.0.tgz", []byte("garbage"), nil)
	return err
}

// tag gives 2.0.0 the tags 1.0.0 holds, or 1.0.0 a tag when it is alone.
func tag(w *world) error {
	p := "left-pad/-/left-pad-2.0.0.tgz"
	if _, err := w.st.Items().Get(w.ctx, w.c.Key, false, p); err != nil {
		p = "left-pad/-/left-pad-1.0.0.tgz"
	}
	return annotateErr(w, p, model.Properties{npm.PropDistTag: {"beta", "rc"}})
}

// tagBeta gives 2.0.0 beta alone, so 1.0.0 keeps rc.
func tagBeta(w *world) error {
	return annotateErr(
		w,
		"left-pad/-/left-pad-2.0.0.tgz",
		model.Properties{npm.PropDistTag: {"beta"}},
	)
}

func annotateErr(w *world, p string, set model.Properties) error {
	it, err := w.st.Items().Get(w.ctx, w.c.Key, false, p)
	if err != nil {
		return err //nolint:wrapcheck // test helper
	}
	return w.items.Annotate(w.ctx, w.c, it, set, nil) //nolint:wrapcheck // test helper
}

func reindex(w *world) error {
	return w.items.Reindex(w.ctx, w.c) //nolint:wrapcheck // test helper
}

// A version whose stored Metadata does not decode fails the property write
// that would rewrite it, rather than replacing it with a guess; a reindex
// rebuilds it.
func TestUnitCorruptMetadata(t *testing.T) {
	w := newWorld(t)
	p1, p2 := "left-pad/-/left-pad-1.0.0.tgz", "left-pad/-/left-pad-2.0.0.tgz"
	w.deploy(p1, pkg("left-pad", "1.0.0", ""), model.Properties{npm.PropDistTag: {"beta"}})
	w.deploy(p2, pkg("left-pad", "2.0.0", ""), nil)
	p, err := w.st.Packages().Find(w.ctx, w.c.Key, "left-pad")
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"1.0.0", "2.0.0"} {
		pv, err := w.st.Packages().Version(w.ctx, p.ID, v)
		if err != nil {
			t.Fatal(err)
		}
		pv.Metadata = []byte("{")
		if _, err := w.st.Packages().PutVersion(w.ctx, pv); err != nil {
			t.Fatal(err)
		}
	}
	for _, set := range []model.Properties{
		{npm.PropDistTag: {"beta"}}, {npm.PropDeprecated: {"x"}},
	} {
		if err := annotateErr(w, p2, set); err == nil {
			t.Fatalf("%v: annotated over corrupt metadata", set)
		}
	}
	// A new version asks the others which has latest.
	if _, err := w.tryDeploy("left-pad/-/left-pad-3.0.0.tgz", pkg("left-pad", "3.0.0", ""),
		nil); err == nil {
		t.Fatal("deployed beside corrupt metadata")
	}
	if err := attest(w); err == nil {
		t.Fatal("attested over corrupt metadata")
	}
	if err := reindex(w); err != nil {
		t.Fatal(err)
	}
	if got := w.tags("left-pad"); len(got["1.0.0"]) != 1 {
		t.Fatalf("reindexed %v", got)
	}
}
