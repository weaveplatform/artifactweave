package artifacts

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// TestUnitBundleSourcesFile: the module binds BundleSources. File reads
// one file as the caller and returns it as a query would, with its
// repository's package type and class and the time it was deployed; Query
// returns the same for every file a query selects, a remote's cached file
// included under <remote>-cache with the remote's class. A missing file
// and one the caller may not read are both not found, a repository that
// cannot be a source is invalid, and a caller who is no user is forbidden.
func TestUnitBundleSourcesFile(t *testing.T) {
	m := newModule(t)
	ctx := t.Context()
	for _, c := range []repo.Config{
		{Key: "libs", Class: repo.Local, PackageType: repo.NPM},
		{Key: "other", Class: repo.Local, PackageType: repo.Generic},
		{Key: "up", Class: repo.Remote, PackageType: repo.Generic, URL: "https://up.example"},
	} {
		if err := m.store.Repos().Create(ctx, *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
	}
	sums := kernel.Checksums{
		SHA256: strings.Repeat("a", 64), SHA1: strings.Repeat("b", 40), MD5: strings.Repeat("c", 32),
	}
	// A file deployed again an hour after it was created: the source has
	// the time of its creation.
	deployed := time.Date(2026, 12, 30, 19, 24, 33, 0, time.UTC)
	it, err := m.store.Items().Put(ctx, model.Item{
		RepoKey: "libs", Name: "d/f.tgz", Size: 9, Actual: sums, Created: deployed, Modified: deployed.Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.store.Items().SetProperties(ctx, it.ID, model.Properties{"k": {"v"}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, other := range []model.Item{
		{RepoKey: "other", Name: "o.txt", Size: 1, Actual: sums, Created: deployed, Modified: deployed},
		{RepoKey: "up", Cached: true, Name: "c.txt", Size: 2, Actual: sums, Created: deployed, Modified: deployed},
	} {
		if _, err := m.store.Items().Put(ctx, other); err != nil {
			t.Fatal(err)
		}
	}
	admin := accessapi.WithCaller(ctx, kernel.Principal{Name: "admin", Admin: true}, &accessapitest.Decider{Admin: true})
	onlyLibs := func(_ accessapi.ResourceType, r accessapi.Repo, _ string, want accessapi.Actions) bool {
		return r.Key == "libs" && want == accessapi.ActionRead
	}
	dev := accessapi.WithCaller(ctx, kernel.Principal{Name: "dev"},
		&accessapitest.Decider{AllowsFunc: onlyLibs, AllowsFolderFunc: onlyLibs})
	sources := m.API().BundleSources

	want := artifactsapi.BundleSource{
		BundleItem: artifactsapi.BundleItem{
			Repository: "libs", Path: "d/f.tgz", Checksums: sums, Size: 9, Properties: map[string][]string{"k": {"v"}},
		},
		PackageType: repo.NPM, Class: repo.Local, Created: deployed,
	}
	for name, caller := range map[string]context.Context{"an administrator": admin, "a user who may read it": dev} {
		got, err := sources.File(caller, "libs", "d/f.tgz")
		if err != nil || !got.Created.Equal(deployed) {
			t.Fatalf("File for %s = %+v, %v", name, got, err)
		}
		got.Created = want.Created
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("File for %s = %+v, want %+v", name, got, want)
		}
	}
	for name, c := range map[string]struct {
		repository, path string
		want             error
	}{
		"a missing file":                       {"libs", "d/none.tgz", kernel.ErrNotFound},
		"a file the caller may not read":       {"other", "o.txt", kernel.ErrNotFound},
		"a remote the caller reads nothing in": {"up", "c.txt", kernel.ErrNotFound},
	} {
		if _, err := sources.File(dev, c.repository, c.path); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	if _, err := sources.File(admin, "up", "c.txt"); !errors.Is(err, kernel.ErrInvalid) {
		t.Errorf("a remote repository: %v, want kernel.ErrInvalid", err)
	}
	if _, err := sources.File(ctx, "libs", "d/f.tgz"); !errors.Is(err, kernel.ErrForbidden) {
		t.Errorf("without a caller: %v, want kernel.ErrForbidden", err)
	}

	found, err := sources.Query(admin, `items.find().sort({"$asc":["repo","path","name"]})`)
	if err != nil || len(found) != 3 {
		t.Fatalf("Query = %+v, %v", found, err)
	}
	if !found[0].Created.Equal(deployed) {
		t.Fatalf("Query's first file was created at %s, want %s", found[0].Created, deployed)
	}
	found[0].Created = want.Created
	if !reflect.DeepEqual(found[0], want) {
		t.Fatalf("Query's first file = %+v, want %+v", found[0], want)
	}
	if o, c := found[1], found[2]; o.Repository != "other" || o.Class != repo.Local || o.PackageType != repo.Generic ||
		c.Repository != "up-cache" || c.Path != "c.txt" || c.Class != repo.Remote {
		t.Fatalf("Query's other files = %+v, %+v", o, c)
	}
	found, err = sources.Query(dev, `items.find()`)
	if err != nil || len(found) != 1 || found[0].Repository != "libs" {
		t.Fatalf("Query for a user = %+v, %v", found, err)
	}
	if _, err := sources.Query(admin, `items.find(`); !errors.Is(err, kernel.ErrInvalid) {
		t.Errorf("a query that does not parse: %v", err)
	}
	if _, err := sources.Query(ctx, `items.find()`); !errors.Is(err, kernel.ErrForbidden) {
		t.Errorf("a query without a caller: %v", err)
	}
}
