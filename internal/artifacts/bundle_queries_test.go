package artifacts

import (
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

// The module binds BundleQueries, which returns each file the query selects
// as a BundleItem: the key AQL reports, the full path, the actual
// checksums, the size and every property. Its settings' cap applies.
func TestUnitBundleQueries(t *testing.T) {
	m := newModule(t)
	ctx := t.Context()
	c := repo.Config{Key: "libs", Class: repo.Local, PackageType: "generic"}
	if err := m.store.Repos().Create(ctx, *repo.Defaults(&c)); err != nil {
		t.Fatal(err)
	}
	sums := kernel.Checksums{
		SHA256: strings.Repeat("a", 64), SHA1: strings.Repeat("b", 40), MD5: strings.Repeat("c", 32),
	}
	it, err := m.store.Items().Put(ctx, model.Item{RepoKey: "libs", Name: "d/f.txt", Size: 9, Actual: sums})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.store.Items().SetProperties(ctx, it.ID, model.Properties{"k": {"v"}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	admin := accessapi.WithCaller(ctx, kernel.Principal{Name: "admin", Admin: true}, &accessapitest.Decider{Admin: true})
	got, err := m.API().BundleQueries.Resolve(admin, `items.find()`)
	want := []artifactsapi.BundleItem{{
		Repository: "libs", Path: "d/f.txt", Checksums: sums, Size: 9,
		Properties: map[string][]string{"k": {"v"}},
	}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("Resolve = %+v, %v; want %+v", got, err, want)
	}
	if _, err := m.API().BundleQueries.Resolve(ctx, `items.find()`); !errors.Is(err, kernel.ErrForbidden) {
		t.Fatalf("without a caller: %v", err)
	}
	capped := newBundleQueries(m.store, nil, Settings{AQLMaxResults: 1})
	if _, err := m.store.Items().Put(ctx, model.Item{RepoKey: "libs", Name: "g.txt"}); err != nil {
		t.Fatal(err)
	}
	if _, err := capped.Resolve(admin, `items.find()`); !errors.Is(err, kernel.ErrInvalid) {
		t.Fatalf("over the cap: %v", err)
	}
}
