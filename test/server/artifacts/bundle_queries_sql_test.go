package artifacts_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	accessmodule "github.com/weaveplatform/artifactweave/internal/access"
	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	appsql "github.com/weaveplatform/artifactweave/internal/app/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/sql/postgres"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/sql/sqlite"
	appstoretest "github.com/weaveplatform/artifactweave/internal/app/storetest"
	"github.com/weaveplatform/artifactweave/internal/artifacts"
	artifactshttp "github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	artmodel "github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
	pgdrv "github.com/weaveplatform/artifactweave/internal/platform/sql/postgres"
	platsqltest "github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/test/server/support"
)

// bundleQueryFields are the fields both answers are compared on: every row
// of the endpoint's answer carries them, and a bundle item holds them.
const bundleQueryFields = `.include("repo","path","name","type","size","sha256",` +
	`"actual_sha1","actual_md5","property")`

// TestAccBundleQueriesMatchAQL runs a fixed set of items.find queries through
// POST /api/search/aql and through the artifacts module's
// BundleQueries.Resolve, as an administrator and as a user who reads one
// repository, on SQLite and PostgreSQL, and requires the same files with the
// same checksums, sizes and properties (RB-02, #2082). The endpoint's folder
// rows are the only ones Resolve leaves out.
func TestAccBundleQueriesMatchAQL(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			ctx := t.Context()
			var db *appsql.Store
			var err error
			if backend == "sqlite" {
				db, err = sqlite.Open(ctx, filepath.Join(t.TempDir(), "aw.db"), sqlite.Options{})
			} else {
				db, err = postgres.Open(ctx, platsqltest.PostgresDSN(t), postgres.Options{})
				if err == nil {
					appstoretest.Reset(t, db.DB(), pgdrv.Dialect)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			bundleQueryWorld(t, db)
			a, err := authn.NewAuthenticator(db.Users(), db.Settings(), authn.Options{Hash: testHash})
			if err != nil {
				t.Fatal(err)
			}
			blobs, err := fs.New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			access, err := accessmodule.New(accessmodule.Deps{Store: db, Authenticator: a})
			if err != nil {
				t.Fatal(err)
			}
			const scan = 2
			h := New(Config{
				Store: db, Blobs: blobs, Auth: a, Access: access.API(),
				AQL: artifactshttp.AQLLimits{MaxResults: 100, ScanFactor: scan, Timeout: time.Minute},
			})
			m, err := artifacts.New(artifacts.Deps{
				Store: db, Access: access.API(),
				Settings: artifacts.Settings{AQLMaxResults: 100, AQLScanFactor: scan, AQLTimeout: time.Minute},
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(m.Close)
			resolve := m.API().BundleQueries
			for _, user := range []string{"admin", "deployer"} {
				p, err := a.Basic(ctx, user, "pw")
				if err != nil {
					t.Fatal(err)
				}
				p, d, err := access.API().Authorizer.Authorize(ctx, p, false)
				if err != nil {
					t.Fatal(err)
				}
				caller := accessapi.WithCaller(ctx, p, d)
				for _, find := range []string{
					`items.find()`,
					`items.find({"type":"any"})`,
					`items.find({"repo":"libs-local","name":{"$match":"*.txt"}})`,
					`items.find({"@k":"v"})`,
					`items.find({"$or":[{"repo":"other-local"},{"path":{"$match":"a*"}}]})`,
				} {
					for _, query := range []string{
						find + bundleQueryFields,
						find + bundleQueryFields + `.sort({"$asc":["name"]}).limit(2)`,
					} {
						rec := do(t, h, http.MethodPost, aqlURL, basic(user, "pw"), query)
						if rec.Code != http.StatusOK {
							t.Fatalf("%s %s: %d %s", user, query, rec.Code, rec.Body)
						}
						want := endpointFiles(t, rec.Body.Bytes())
						items, err := resolve.Resolve(caller, query)
						if err != nil {
							t.Fatalf("%s %s: %v", user, query, err)
						}
						var got []string
						for _, it := range items {
							got = append(got, bundleRow(it.Repository, it.Path, it.Size, it.Checksums, it.Properties))
						}
						if !slices.Equal(got, want) {
							t.Errorf("%s %s:\nResolve  %q\nendpoint %q", user, query, got, want)
						}
						if find == `items.find()` && len(got) != map[string]int{"admin": 6, "deployer": 3}[user] &&
							!strings.Contains(query, "limit") {
							t.Errorf("%s %s: %d files %q", user, query, len(got), got)
						}
						if user == "deployer" && slices.ContainsFunc(got, func(s string) bool {
							return !strings.HasPrefix(s, "libs-local/") || strings.Contains(s, "hidden/")
						}) {
							t.Errorf("%s %s: unreadable files %q", user, query, got)
						}
					}
				}
			}
		})
	}
}

// bundleQueryWorld seeds db: libs-local, whose excludes pattern hides
// hidden/**, and other-local, with files whose names sort differently from
// their paths, one with properties, and a folder; deployer reads libs-local.
func bundleQueryWorld(t *testing.T, db *appsql.Store) {
	t.Helper()
	ctx := t.Context()
	support.Seed(t, db)
	if err := db.Users().Create(ctx, accesstest.User{Name: "deployer", PasswordHash: support.CheapHash}); err != nil {
		t.Fatal(err)
	}
	if err := db.Permissions().Create(ctx, accesstest.Permission{
		Name: "read-libs",
		Resources: map[accessapi.ResourceType]accesstest.Resource{accessapi.ResourceArtifact: {
			Actions: accesstest.Grants{Users: map[string]accessapi.Actions{"deployer": accessapi.ActionRead}},
			Targets: map[string]accesstest.Target{"libs-local": {Include: []string{"**"}}},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []repo.Config{
		{Key: "libs-local", Class: repo.Local, ExcludesPattern: new("hidden/**")},
		{Key: "other-local", Class: repo.Local},
	} {
		if err := db.Repos().Create(ctx, *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
	}
	for n, f := range []struct{ repo, path string }{
		{"libs-local", "a"},
		{"libs-local", "a/z.txt"},
		{"libs-local", "a/b/y.txt"},
		{"libs-local", "b/x.bin"},
		{"libs-local", "hidden/w.txt"},
		{"other-local", "a/v.txt"},
		{"other-local", "u.txt"},
	} {
		d := fmt.Sprint(n)
		it, err := db.Items().Put(ctx, artmodel.Item{
			RepoKey: f.repo, Name: f.path, Folder: f.path == "a", Size: int64(10 + n),
			Actual: kernel.Checksums{
				SHA256: strings.Repeat(d, 64), SHA1: strings.Repeat(d, 40), MD5: strings.Repeat(d, 32),
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if n%2 == 1 {
			if err := db.Items().SetProperties(ctx, it.ID,
				artmodel.Properties{"k": {"v"}, "multi": {"x", "y"}}, time.Now()); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// endpointFiles is the endpoint's file rows as bundleRow renders them, in the
// order Resolve returns them: by repository, then path.
func endpointFiles(t *testing.T, body []byte) []string {
	t.Helper()
	var res struct {
		Results []struct {
			Repo, Path, Name, Type string
			Size                   int64
			SHA256                 string `json:"sha256"`
			SHA1                   string `json:"actual_sha1"`
			MD5                    string `json:"actual_md5"`
			Properties             []struct{ Key, Value string }
		}
	}
	if err := json.Unmarshal(body, &res); err != nil {
		t.Fatal(err)
	}
	type row struct{ repo, path, text string }
	var rows []row
	for _, r := range res.Results {
		if r.Type != "file" {
			continue
		}
		full := artmodel.Item{Path: r.Path, Name: r.Name}.FullPath()
		props := map[string][]string{}
		for _, p := range r.Properties {
			props[p.Key] = append(props[p.Key], p.Value)
		}
		rows = append(rows, row{r.Repo, full, bundleRow(r.Repo, full, r.Size,
			kernel.Checksums{SHA256: r.SHA256, SHA1: r.SHA1, MD5: r.MD5}, props)})
	}
	slices.SortFunc(rows, func(a, b row) int {
		if c := strings.Compare(a.repo, b.repo); c != 0 {
			return c
		}
		return strings.Compare(a.path, b.path)
	})
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.text)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// bundleRow renders a file for comparison, its properties' values sorted.
func bundleRow(repoKey, path string, size int64, sums kernel.Checksums, props map[string][]string) string {
	keys := make([]string, 0, len(props))
	for k, vs := range props {
		vs = slices.Clone(vs)
		slices.Sort(vs)
		keys = append(keys, k+"="+strings.Join(vs, ","))
	}
	slices.Sort(keys)
	return fmt.Sprintf("%s/%s %d %s %s %s %v", repoKey, path, size, sums.SHA256, sums.SHA1, sums.MD5, keys)
}
