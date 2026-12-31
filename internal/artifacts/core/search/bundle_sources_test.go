package search

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

var errSourceStore = errors.New("the store is unavailable")

// sourceStore is bundleWorld's store with reads a test can change: hidden
// repositories are left out of the list, as one created after the list was
// read would be; getErr fails the read of a repository by key, and itemErr
// and propsErr the reads of a file and of its properties.
type sourceStore struct {
	*inmem.Store
	hidden            map[string]bool
	getErr            map[string]error
	itemErr, propsErr error
}

func (s sourceStore) Repos() port.RepoStore { return sourceRepos{s.Store.Repos(), s} }

func (s sourceStore) Items() port.ItemStore { return sourceItems{s.Store.Items(), s} }

type sourceRepos struct {
	port.RepoStore
	s sourceStore
}

func (r sourceRepos) List(ctx context.Context, f port.RepoFilter) ([]repo.Config, error) {
	all, err := r.RepoStore.List(ctx, f)
	return slices.DeleteFunc(all, func(c repo.Config) bool { return r.s.hidden[c.Key] }), err
}

func (r sourceRepos) Get(ctx context.Context, key string) (repo.Config, error) {
	if err := r.s.getErr[key]; err != nil {
		return repo.Config{}, err
	}
	return r.RepoStore.Get(ctx, key)
}

type sourceItems struct {
	port.ItemStore
	s sourceStore
}

func (i sourceItems) Get(ctx context.Context, repoKey string, cached bool, fullPath string) (model.Item, error) {
	if i.s.itemErr != nil {
		return model.Item{}, i.s.itemErr
	}
	return i.ItemStore.Get(ctx, repoKey, cached, fullPath)
}

func (i sourceItems) Properties(ctx context.Context, id int64) (model.Properties, error) {
	if i.s.propsErr != nil {
		return nil, i.s.propsErr
	}
	return i.ItemStore.Properties(ctx, id)
}

func sourcePaths(files []SourceFile) []string {
	out := make([]string, 0, len(files))
	for _, f := range files {
		out = append(out, f.Hit.Item.ReportedRepoKey()+"/"+f.Hit.Item.FullPath()+" "+string(f.Repo.Class))
	}
	return out
}

// Sources returns what Files returns, each file with its repository's
// configuration, and refuses none for its repository: a remote's cached
// file comes with the remote. A file of a repository that the query's own
// list lacks is read by key; one whose repository is gone is left out, and
// a fault of that read is the query's.
func TestUnitBundleQuerySources(t *testing.T) {
	st := bundleWorld(t)
	admin := as(t.Context(), adminCaller, &accessapitest.Decider{Admin: true})
	const query = `items.find().sort({"$asc":["repo","path","name"]})`
	want := []string{
		"libs/a/one.txt local", "libs/a/two.txt local", "libs/secret/s.txt local", "other/o.txt local", "up-cache/c.txt remote",
	}
	files, err := BundleQuery{Store: st}.Sources(admin, query)
	if err != nil || !slices.Equal(sourcePaths(files), want) {
		t.Fatalf("Sources = %v, %v; want %v", sourcePaths(files), err, want)
	}
	if one := files[0]; one.Repo.Key != "libs" || one.Repo.PackageType != "generic" || one.Hit.Item.Actual != sums("1") ||
		!slices.Equal(one.Hit.Properties["multi"], []string{"x", "y"}) {
		t.Fatalf("the first file is %+v", one)
	}
	dev := as(t.Context(), kernel.Principal{Name: "dev"}, onlyLibs())
	files, err = BundleQuery{Store: st}.Sources(dev, query)
	if err != nil || !slices.Equal(sourcePaths(files), []string{"libs/a/one.txt local", "libs/a/two.txt local", "up-cache/c.txt remote"}) {
		t.Fatalf("Sources for a user = %v, %v", sourcePaths(files), err)
	}

	late := sourceStore{Store: st, hidden: map[string]bool{"other": true}}
	files, err = BundleQuery{Store: late}.Sources(admin, query)
	if err != nil || !slices.Equal(sourcePaths(files), want) {
		t.Fatalf("Sources with a repository the list lacks = %v, %v; want %v", sourcePaths(files), err, want)
	}
	late.getErr = map[string]error{"other": kernel.ErrNotFound}
	files, err = BundleQuery{Store: late}.Sources(admin, query)
	if err != nil || !slices.Equal(sourcePaths(files), append(slices.Clone(want[:3]), want[4])) {
		t.Fatalf("Sources with a repository that is gone = %v, %v", sourcePaths(files), err)
	}
	late.getErr = map[string]error{"other": errSourceStore}
	if _, err = (BundleQuery{Store: late}).Sources(admin, query); !errors.Is(err, errSourceStore) {
		t.Fatalf("Sources with a repository read that fails = %v", err)
	}
	if _, err = (BundleQuery{Store: st}).Sources(admin, `items.find(`); !errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("Sources of a query that does not parse = %v", err)
	}
}

// File reads one file as the caller, with its properties and its
// repository. No repository, no file, a folder, a file the caller may not
// read and one the repository's patterns hide all answer as not found; a
// repository that cannot be a source is invalid, but only to a caller who
// may read something in it; a caller who is no user is forbidden; and a
// fault of any read is a fault.
func TestUnitBundleQueryFile(t *testing.T) {
	st := bundleWorld(t)
	ctx := t.Context()
	storing := repo.Config{Key: "release-bundles-v2", Class: repo.Local, PackageType: repo.ReleaseBundles}
	virtual := repo.Config{Key: "virt", Class: repo.Virtual, PackageType: "generic", Repositories: []string{"libs"}}
	federated := repo.Config{Key: "fed", Class: repo.Federated, PackageType: "generic"}
	for _, c := range []repo.Config{storing, virtual, federated} {
		if err := st.Repos().Create(ctx, *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
	}
	for _, it := range []model.Item{
		{RepoKey: "fed", Name: "f.txt", Size: 8, Actual: sums("6")},
		{RepoKey: "release-bundles-v2", Name: "app/1/release-bundle.json.evd", Size: 9, Actual: sums("7")},
	} {
		if _, err := st.Items().Put(ctx, it); err != nil {
			t.Fatal(err)
		}
	}
	admin := as(ctx, adminCaller, &accessapitest.Decider{Admin: true})
	dev := as(ctx, kernel.Principal{Name: "dev"}, onlyLibs())
	b := BundleQuery{Store: st}

	got, err := b.File(admin, "libs", "/a/one.txt/")
	if err != nil || got.Repo.Key != "libs" || got.Repo.Class != repo.Local || got.Hit.Item.FullPath() != "a/one.txt" ||
		got.Hit.Item.Actual != sums("1") || got.Hit.Item.Size != 3 || !slices.Equal(got.Hit.Properties["k"], []string{"v"}) ||
		!slices.Equal(got.Hit.Properties["multi"], []string{"x", "y"}) {
		t.Fatalf("File = %+v, %v", got, err)
	}
	if got, err = b.File(dev, "libs", "a/two.txt"); err != nil || got.Hit.Item.Actual != sums("2") || len(got.Hit.Properties) != 0 {
		t.Fatalf("File for a user = %+v, %v", got, err)
	}
	if got, err = b.File(admin, "fed", "f.txt"); err != nil || got.Repo.Class != repo.Federated {
		t.Fatalf("File of a federated repository = %+v, %v", got, err)
	}

	for name, c := range map[string]struct {
		caller           context.Context
		repository, path string
		want             error
	}{
		"no repository":                       {admin, "nowhere", "a/one.txt", kernel.ErrNotFound},
		"no file":                             {admin, "libs", "a/none.txt", kernel.ErrNotFound},
		"no path":                             {admin, "libs", "", kernel.ErrNotFound},
		"a folder":                            {admin, "libs", "a", kernel.ErrNotFound},
		"a file the patterns hide":            {admin, "libs", "secret/s.txt", kernel.ErrNotFound},
		"a file the caller may not read":      {dev, "other", "o.txt", kernel.ErrNotFound},
		"a remote repository":                 {admin, "up", "c.txt", kernel.ErrInvalid},
		"a virtual repository":                {admin, "virt", "a/one.txt", kernel.ErrInvalid},
		"a storing repository":                {admin, "release-bundles-v2", "app/1/release-bundle.json.evd", kernel.ErrInvalid},
		"a remote the caller reads":           {dev, "up", "c.txt", kernel.ErrInvalid},
		"no source, to a caller without Read": {as(ctx, kernel.Principal{Name: "eve"}, &accessapitest.Decider{}), "up", "c.txt", kernel.ErrNotFound},
		"no caller":                           {ctx, "libs", "a/one.txt", kernel.ErrForbidden},
		"anonymous": {
			kernel.WithPrincipal(ctx, kernel.Principal{Name: "anonymous", Anonymous: true}), "libs", "a/one.txt", kernel.ErrForbidden,
		},
	} {
		if _, err := b.File(c.caller, c.repository, c.path); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}

	// A caller with no decider and no authorizer to evaluate one.
	if _, err := b.File(kernel.WithPrincipal(ctx, kernel.Principal{Name: "dev"}), "libs", "a/one.txt"); err == nil ||
		errors.Is(err, kernel.ErrNotFound) || errors.Is(err, kernel.ErrForbidden) {
		t.Errorf("without a decider: %v, want a fault", err)
	}
	for name, s := range map[string]sourceStore{
		"the repository's read fails": {Store: st, getErr: map[string]error{"libs": errSourceStore}},
		"the file's read fails":       {Store: st, itemErr: errSourceStore},
		"the properties' read fails":  {Store: st, propsErr: errSourceStore},
	} {
		if _, err := (BundleQuery{Store: s}).File(admin, "libs", "a/one.txt"); !errors.Is(err, errSourceStore) ||
			errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("%s: %v, want the store's fault", name, err)
		}
	}
	if CanBeSource(storing) || CanBeSource(virtual) || !CanBeSource(federated) ||
		!CanBeSource(repo.Config{Class: repo.Local, PackageType: "generic"}) {
		t.Error("CanBeSource does not keep to local and federated repositories that store no release bundles")
	}
}

// Stored turns a file another read already found into a source file, with
// its repository and every property, asking no permission. A repository
// that is gone and a fault of either read are errors.
func TestUnitBundleQueryStored(t *testing.T) {
	st := bundleWorld(t)
	ctx := t.Context()
	it, err := st.Items().Get(ctx, "libs", false, "a/one.txt")
	if err != nil {
		t.Fatal(err)
	}
	got, err := BundleQuery{Store: st}.Stored(ctx, it)
	if err != nil || got.Repo.Key != "libs" || got.Repo.Class != repo.Local || got.Hit.Item.ID != it.ID ||
		!slices.Equal(got.Hit.Properties["multi"], []string{"x", "y"}) {
		t.Fatalf("Stored = %+v, %v", got, err)
	}
	gone := it
	gone.RepoKey = "nowhere"
	if _, err := (BundleQuery{Store: st}).Stored(ctx, gone); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("a file of a repository that is gone: %v", err)
	}
	for name, s := range map[string]sourceStore{
		"the repository's read fails": {Store: st, getErr: map[string]error{"libs": errSourceStore}},
		"the properties' read fails":  {Store: st, propsErr: errSourceStore},
	} {
		if _, err := (BundleQuery{Store: s}).Stored(ctx, it); !errors.Is(err, errSourceStore) {
			t.Errorf("%s: %v, want the store's fault", name, err)
		}
	}
}
