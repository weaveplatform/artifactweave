package golang_test

import (
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/mod/sumdb"
	"golang.org/x/mod/sumdb/note"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/upstream/fakeupstream"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

const (
	sumDBRoot   = "sumdb/sum.golang.org/"
	sumDBLookup = "lookup/example.com/!team/!mod@v1.0.0"
	sumDBTile   = "tile/8/0/000.p/2"
	sumDBLatest = "latest"
)

var sumDBPaths = []string{sumDBLatest, sumDBLookup, sumDBTile}

// sumDBWorld is goVirtualWorld with a checksum database of two records at an
// origin of its own. auditor may read the remote and nothing more.
type sumDBWorld struct {
	*harness.RemoteWorld
	db *fakeupstream.Server
	// answers are the database's, by the path below its root.
	answers map[string]fakeupstream.Resource
}

func newSumDBWorld(t *testing.T, mutate ...func(*config.Config)) *sumDBWorld {
	t.Helper()
	db := fakeupstream.New(t, fakeupstream.Options{})
	w := &sumDBWorld{db: db, answers: sumDBAnswers(t)}
	for path, answer := range w.answers {
		db.Set("/"+path, answer)
	}
	w.RemoteWorld = goVirtualWorld(t, append([]func(*config.Config){func(cfg *config.Config) {
		cfg.Go.SumDB.URL = db.URL
		cfg.Remote.AllowedPrivateOrigins = []string{db.URL}
	}}, mutate...)...)
	if err := w.Runtime.Store.Users().Create(t.Context(), accesstest.User{
		Name: "auditor", PasswordHash: cheapHash,
	}); err != nil {
		t.Fatal(err)
	}
	if err := w.Runtime.Store.Permissions().Create(t.Context(), accesstest.Permission{
		Name: "audit",
		Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
			Actions: accesstest.Grants{Users: map[string]api.Actions{"auditor": api.ActionRead}},
			Targets: map[string]accesstest.Target{"remote": {}},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	return w
}

// sumDBAnswers are what a database holding two modules answers, with the
// Cache-Control sum.golang.org sends.
func sumDBAnswers(t *testing.T) map[string]fakeupstream.Resource {
	t.Helper()
	signer, _, err := note.GenerateKey(rand.Reader, "sum.golang.org")
	if err != nil {
		t.Fatal(err)
	}
	server := sumdb.NewServer(sumdb.NewTestServer(signer, func(path, version string) ([]byte, error) {
		id := path + " " + version
		return []byte(id + " h1:zip=\n" + id + "/go.mod h1:mod=\n"), nil
	}))
	answers := map[string]fakeupstream.Resource{}
	// The lookups come first: they grow the tree the others describe.
	for _, path := range []string{"lookup/example.com/first@v1.0.0", sumDBLookup, sumDBLatest, sumDBTile} {
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/"+path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
		maxAge := "max-age=10800"
		if path == sumDBLatest {
			maxAge = "max-age=300"
		}
		answers[path] = fakeupstream.Resource{Body: rec.Body.Bytes(), Header: http.Header{
			"Content-Type":  {rec.Header().Get("Content-Type")},
			"Cache-Control": {maxAge},
		}}
	}
	return answers
}

func (w *sumDBWorld) get(key, path, user string) *httptest.ResponseRecorder {
	w.T.Helper()
	return w.Request(http.MethodGet, goBase+key+"/"+sumDBRoot+path, user, "")
}

// wantAnswer reads path and compares it with the database's bytes.
func (w *sumDBWorld) wantAnswer(key, path, user string) {
	w.T.Helper()
	rec := w.get(key, path, user)
	if want := string(w.answers[path].Body); rec.Code != http.StatusOK || rec.Body.String() != want {
		w.T.Errorf("%s/%s as %s: %d %q, want 200 %q", key, path, user, rec.Code, rec.Body, want)
	}
}

// age makes the copy kept of path last validated d ago.
func (w *sumDBWorld) age(path string, d time.Duration) {
	w.T.Helper()
	cache := w.Runtime.Store.RemoteCache()
	entries, _, err := cache.Exact(w.T.Context(), w.Repo.Key, sumDBRoot+path, kernel.Page{Limit: 10})
	if err != nil || len(entries) != 1 {
		w.T.Fatalf("%s: %d entries kept, %v", path, len(entries), err)
	}
	if err := cache.Revalidate(w.T.Context(), entries[0].Token, time.Now().Add(-d)); err != nil {
		w.T.Fatal(err)
	}
}

func TestAccGoSumDBRemote(t *testing.T) {
	for _, key := range []string{"remote", "virtual"} {
		t.Run(key, func(t *testing.T) {
			w := newSumDBWorld(t)
			if rec := w.get(key, "supported", "admin"); rec.Code != http.StatusOK || rec.Body.Len() != 0 {
				t.Errorf("supported: %d %q, want an empty 200", rec.Code, rec.Body)
			}
			if n := w.db.Count("", ""); n != 0 {
				t.Errorf("supported made %d requests", n)
			}
			for _, path := range sumDBPaths {
				w.wantAnswer(key, path, "admin")
				if n := w.db.Count(http.MethodGet, "/"+path); n != 1 {
					t.Errorf("%s: %d GET requests, want 1", path, n)
				}
			}
			n := w.db.Count("", "")
			for _, path := range sumDBPaths {
				w.wantAnswer(key, path, "admin")
			}
			if again := w.db.Count("", ""); again != n {
				t.Errorf("the repeated reads made %d requests", again-n)
			}
			rec := w.get(key, "lookup/example.com/unknown@v1.0.0", "admin")
			if rec.Code != http.StatusNotFound {
				t.Errorf("unknown module: %d %q, want 404", rec.Code, rec.Body)
			}
			n = w.db.Count("", "")
			for _, path := range []string{"tile/8/data/000", "tile/9/0/000", "lookup/example.com/m", "other"} {
				if rec := w.get(key, path, "admin"); rec.Code != http.StatusNotFound {
					t.Errorf("%s: %d %q, want 404", path, rec.Code, rec.Body)
				}
			}
			if again := w.db.Count("", ""); again != n {
				t.Errorf("undocumented paths made %d requests", again-n)
			}
			if n := w.Upstream.Count("", ""); n != 0 {
				t.Errorf("the module proxy got %d requests", n)
			}
		})
	}
}

func TestAccGoSumDBCache(t *testing.T) {
	// Each path with an age inside its max-age and one after it.
	ages := []struct {
		path          string
		inside, after time.Duration
	}{
		{sumDBLatest, 200 * time.Second, 400 * time.Second},
		{sumDBLookup, 10000 * time.Second, 11000 * time.Second},
		{sumDBTile, 10000 * time.Second, 11000 * time.Second},
	}
	for name, hardFail := range map[string]bool{"stale copy": false, "hardFail": true} {
		t.Run(name, func(t *testing.T) {
			w := newSumDBWorld(t)
			w.Repo.HardFail = &hardFail
			w.Update()
			for _, c := range ages {
				w.wantAnswer("remote", c.path, "admin")
				n := w.db.Count("", "/"+c.path)
				w.age(c.path, c.inside)
				w.wantAnswer("remote", c.path, "auditor")
				if again := w.db.Count("", "/"+c.path); again != n {
					t.Errorf("%s: %d requests inside its max-age", c.path, again-n)
				}
				w.age(c.path, c.after)
				w.wantAnswer("remote", c.path, "admin")
				if again := w.db.Count("", "/"+c.path); again == n {
					t.Errorf("%s: not asked for again after its max-age", c.path)
				}
			}
			w.db.Close()
			for _, c := range ages {
				w.wantAnswer("remote", c.path, "auditor")
				// hardFail refuses no copy the cache holds, as for any file.
				w.age(c.path, c.after)
				w.wantAnswer("remote", c.path, "auditor")
				w.wantAnswer("remote", c.path, "admin")
			}
			if rec := w.get("remote", "lookup/example.com/first@v1.0.0", "admin"); rec.Code < http.StatusInternalServerError {
				t.Errorf("not kept: %d %q, want a source error", rec.Code, rec.Body)
			}
		})
	}
	t.Run("offline", func(t *testing.T) {
		w := newSumDBWorld(t)
		for _, c := range ages[:2] {
			w.wantAnswer("remote", c.path, "admin")
			w.age(c.path, c.after)
		}
		offline := true
		w.Repo.Offline = &offline
		w.Update()
		n := w.db.Count("", "")
		for _, c := range ages[:2] {
			w.wantAnswer("remote", c.path, "auditor")
		}
		if rec := w.get("remote", sumDBTile, "auditor"); rec.Code != http.StatusNotFound {
			t.Errorf("not kept: %d %q, want 404", rec.Code, rec.Body)
		}
		if again := w.db.Count("", ""); again != n {
			t.Errorf("an offline remote made %d requests", again-n)
		}
	})
}

// TestAccGoSumDBFillNeedsDeploy: with an empty cache a caller with Read
// alone is refused and nothing is kept; once a caller with Deploy/Cache has
// filled it, Read is enough.
func TestAccGoSumDBFillNeedsDeploy(t *testing.T) {
	for _, key := range []string{"remote", "virtual"} {
		t.Run(key, func(t *testing.T) {
			w := newSumDBWorld(t)
			cache := w.Runtime.Store.RemoteCache()
			for _, path := range sumDBPaths {
				at := sumDBRoot + path
				want := "Rejected artifact download request: User auditor is not permitted to deploy '" + at +
					"' into 'remote-cache:" + at + "'.\n"
				if rec := w.get(key, path, "auditor"); rec.Code != http.StatusForbidden || rec.Body.String() != want {
					t.Errorf("%s: %d %q, want 403 %q", path, rec.Code, rec.Body, want)
				}
				entries, _, err := cache.Exact(t.Context(), w.Repo.Key, at, kernel.Page{Limit: 10})
				if err != nil {
					t.Fatal(err)
				}
				for _, e := range entries {
					if e.Blob.Checksums.SHA256 != "" {
						t.Errorf("%s: the refused read was kept", path)
					}
				}
				if n := w.db.Count(http.MethodGet, "/"+path); n != 0 {
					t.Errorf("%s: the refused read downloaded it %d times", path, n)
				}
				w.wantAnswer(key, path, "admin")
				w.wantAnswer(key, path, "auditor")
			}
		})
	}
}

// TestAccGoSumDBCredentials: the remote's credentials go to its own upstream
// and never to the database.
func TestAccGoSumDBCredentials(t *testing.T) {
	const m = "example.com/private"
	w := newSumDBWorld(t)
	w.Repo.Username, w.Repo.Password = "origin", "origin-secret"
	w.Update()
	seedVirtualModule(t, w.RemoteWorld, m, "v1.0.0", "remote")
	for _, path := range sumDBPaths {
		w.wantAnswer("virtual", path, "admin")
	}
	if rec := w.Request(http.MethodGet, goBase+"virtual/"+m+"/@v/v1.0.0.mod", "admin", ""); rec.Code != http.StatusOK {
		t.Fatalf("module read: %d %s", rec.Code, rec.Body)
	}
	requests := w.Upstream.Requests()
	if len(requests) == 0 {
		t.Fatal("the module proxy got no request")
	}
	for _, r := range requests {
		if _, sent := r.Header["Authorization"]; !sent {
			t.Errorf("%s %s: the module proxy got no credentials", r.Method, r.Path)
		}
	}
	if len(w.db.Requests()) == 0 {
		t.Fatal("the database got no request")
	}
	for _, r := range w.db.Requests() {
		for _, name := range []string{"Authorization", "Cookie"} {
			if _, sent := r.Header[name]; sent {
				t.Errorf("%s %s: the database got a %s header", r.Method, r.Path, name)
			}
		}
	}
}

// TestAccGoSumDBOutage: an outage of the database is never an unknown module,
// and neither host's outage touches the other's reads.
func TestAccGoSumDBOutage(t *testing.T) {
	const m = "example.com/uncached"
	t.Run("database", func(t *testing.T) {
		w := newSumDBWorld(t)
		w.db.Set("/"+sumDBLookup, fakeupstream.Resource{Fault: fakeupstream.Fault{DropConnection: true}})
		// Ten failures would put the module proxy in the assumed-offline
		// state, in which every uncached read answers 404.
		for i := range 13 {
			if rec := w.get("virtual", sumDBLookup, "admin"); rec.Code < http.StatusInternalServerError {
				t.Fatalf("read %d: %d %q, want a source error", i, rec.Code, rec.Body)
			}
		}
		seedVirtualModule(t, w.RemoteWorld, m, "v1.0.0", "remote")
		if rec := w.Request(http.MethodGet, goBase+"virtual/"+m+"/@v/v1.0.0.mod", "admin", ""); rec.Code != http.StatusOK {
			t.Errorf("uncached module read: %d %q", rec.Code, rec.Body)
		}
		w.db.Set("/"+sumDBLookup, fakeupstream.Resource{Status: http.StatusInternalServerError})
		if rec := w.get("virtual", sumDBLookup, "admin"); rec.Code < http.StatusInternalServerError {
			t.Errorf("failing database: %d %q", rec.Code, rec.Body)
		}
		// Neither a malformed answer nor an oversized one is kept or relayed.
		for _, body := range []string{"<html></html>", strings.Repeat("x", 1<<20)} {
			w.db.Set("/"+sumDBLookup, fakeupstream.Resource{Body: []byte(body)})
			if rec := w.get("virtual", sumDBLookup, "admin"); rec.Code < http.StatusInternalServerError || strings.Contains(rec.Body.String(), body) {
				t.Errorf("malformed answer of %d bytes: status %d", len(body), rec.Code)
			}
		}
		w.db.Set("/"+sumDBLookup, w.answers[sumDBLookup])
		w.wantAnswer("virtual", sumDBLookup, "admin")
	})
	for name, tune := range map[string]func(*repo.Config){
		"module proxy, content synchronisation": func(c *repo.Config) {
			c.ContentSynchronisation = &repo.ContentSynchronisation{
				Enabled: true, Properties: &repo.EnabledFlag{Enabled: true},
			}
		},
		"module proxy, synchronised properties": func(c *repo.Config) {
			on := true
			c.SynchronizeProperties = &on
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newSumDBWorld(t)
			tune(&w.Repo)
			w.Update()
			w.wantAnswer("remote", sumDBLookup, "admin")
			w.wantAnswer("remote", sumDBTile, "admin")
			if n := w.Upstream.Count("", ""); n != 0 {
				t.Errorf("the module proxy got %d requests", n)
			}
			w.Upstream.Close()
			w.wantAnswer("remote", "lookup/example.com/first@v1.0.0", "admin")
		})
	}
}

func TestAccGoSumDBDisabled(t *testing.T) {
	w := newSumDBWorld(t, func(cfg *config.Config) { cfg.Go.SumDB.Enabled = false })
	for _, key := range []string{"remote", "virtual", "local", "missing"} {
		for _, path := range append([]string{"supported"}, sumDBPaths...) {
			if rec := w.get(key, path, "admin"); rec.Code != http.StatusNotFound {
				t.Errorf("%s/%s: %d %q, want 404", key, path, rec.Code, rec.Body)
			}
		}
	}
	if n := w.db.Count("", ""); n != 0 {
		t.Errorf("the database got %d requests", n)
	}
}
