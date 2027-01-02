package swift_test

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	appstoretest "github.com/weaveplatform/artifactweave/internal/app/storetest"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/swift"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	platsqltest "github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
)

// The lookup pages by path and name, so a database that orders or compares
// them by its locale would skip or repeat packages. The names here share
// prefixes and differ in case and separators, where such an order differs
// from the byte order.
func TestAccSwiftFindIdentifiersPagesOnBothDatabases(t *testing.T) {
	for name, open := range map[string]func(*testing.T) *appstoretest.SQLStore{
		"sqlite": func(t *testing.T) *appstoretest.SQLStore {
			st, err := appstoretest.OpenSQLite(t.Context(), filepath.Join(t.TempDir(), "aw.db"),
				appstoretest.SQLiteOptions{})
			if err != nil {
				t.Fatal(err)
			}
			return st
		},
		"postgres": func(t *testing.T) *appstoretest.SQLStore {
			st, err := appstoretest.OpenPostgres(t.Context(), platsqltest.PostgresDSN(t), appstoretest.PostgresOptions{})
			if err != nil {
				t.Fatal(err)
			}
			// The test binary shares one server.
			appstoretest.Reset(t, st.DB(), st.Dialect())
			return st
		},
	} {
		t.Run(name, func(t *testing.T) {
			st := open(t)
			t.Cleanup(func() { _ = st.Close() })
			findsInPages(t, st)
		})
	}
}

func findsInPages(t *testing.T, st *appstoretest.SQLStore) {
	t.Helper()
	const url, versions = "https://git.example/many.git", 220
	c := *repo.Defaults(&repo.Config{Key: "swift-local", Class: repo.Local, PackageType: repo.Swift})
	if err := st.Repos().Create(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	// In the byte order of their paths. With a page of 500 releases they
	// fill three, and a package crosses the end of each.
	packages := []string{"acme-x/Many", "acme/MANY", "acme/Many", "acme/Many-A", "acme/Many_A", "acme/many"}
	want := make([]string, 0, len(packages))
	for _, p := range packages {
		want = append(want, strings.Replace(p, "/", ".", 1))
		_, pkg, _ := strings.Cut(p, "/")
		for i := range versions {
			it, err := st.Items().Put(t.Context(), model.Item{
				RepoKey: c.Key, Path: p, Name: fmt.Sprintf("%s-1.%d.0.zip", pkg, i), Size: 1,
				Actual:  kernel.Checksums{SHA256: strings.Repeat("a", 64)},
				Created: time.Now().UTC(),
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := st.Items().SetProperties(t.Context(), it.ID,
				model.Properties{swift.RepositoryURLProperty: {url}}, time.Now()); err != nil {
				t.Fatal(err)
			}
		}
	}
	find := func(readable func(string) bool) []string {
		t.Helper()
		got, err := swift.FindIdentifiers(t.Context(), st.Items(), c, url, readable)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := find(func(string) bool { return true }); !slices.Equal(got, want) {
		t.Errorf("identifiers %v, want %v", got, want)
	}
	// Each package alone, by one release that comes late in its pages.
	for i, p := range packages {
		_, pkg, _ := strings.Cut(p, "/")
		path := p + "/" + pkg + "-1.99.0.zip"
		if got := find(func(at string) bool { return at == path }); !slices.Equal(got, want[i:i+1]) {
			t.Errorf("identifiers %v with Read on %s alone, want %v", got, path, want[i:i+1])
		}
	}
	// No release is offered twice or passed over.
	seen := map[string]int{}
	if got := find(func(at string) bool { seen[at]++; return false }); len(got) != 0 {
		t.Errorf("identifiers %v without Read", got)
	}
	if len(seen) != versions*len(packages) {
		t.Errorf("the pages held %d releases, want %d", len(seen), versions*len(packages))
	}
	for at, n := range seen {
		if n != 1 {
			t.Errorf("%s was read %d times", at, n)
		}
	}
}
