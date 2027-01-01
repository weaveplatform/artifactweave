package golanghttp_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/pkgroute"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	artmodel "github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	goformat "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/golang"
	golanghttp "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/golang/http"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

const (
	sumDBPath   = "/sumdb/sum.golang.org/"
	sumDBLookup = "lookup/example.com/m@v1.0.0"
)

// sumDBFixture is the Go protocol over a store with a repository of every
// kind and a source backend that records each read. reader may read every
// repository but "unreadable", and ghost none.
type sumDBFixture struct {
	h       http.Handler
	db      *inmem.Store
	service *source.Service
	// read are the remotes the backend was asked through, in order.
	read []string
	// asked are the resources it was asked for.
	asked []source.Resource
	// fail is the error the backend answers for a remote's key.
	fail map[string]error
}

func newSumDBFixture(t *testing.T, format goformat.Settings) *sumDBFixture {
	t.Helper()
	ctx := t.Context()
	f := &sumDBFixture{db: inmem.New(), fail: map[string]error{}}
	yes, github := true, "github.com/**"
	readable := map[string]accesstest.Target{}
	for _, c := range []repo.Config{
		{Key: local, Class: repo.Local},
		{Key: "go-fed", Class: repo.Federated},
		{Key: "remote", Class: repo.Remote},
		{Key: "second", Class: repo.Remote},
		{Key: "unreadable", Class: repo.Remote},
		{Key: "dark", Class: repo.Remote, BlackedOut: &yes},
		{Key: "narrow", Class: repo.Remote, IncludesPattern: &github},
		{Key: "scoped", Class: repo.Remote, ProjectScopedReadUpstream: &yes},
		{Key: "open", Class: repo.Remote},
		{Key: "v", Class: repo.Virtual, Repositories: []string{local, "remote", "second"}},
		{Key: "v-second", Class: repo.Virtual, Repositories: []string{"second", "remote"}},
		{Key: "v-unreadable", Class: repo.Virtual, Repositories: []string{"unreadable", "remote"}},
		{Key: "v-dark", Class: repo.Virtual, Repositories: []string{"dark", "remote"}},
		{Key: "v-scoped", Class: repo.Virtual, Repositories: []string{"scoped", "remote"}},
		{Key: "v-nested", Class: repo.Virtual, Repositories: []string{local, "v-dark"}},
		{Key: "v-narrow", Class: repo.Virtual, IncludesPattern: &github, Repositories: []string{"narrow", "remote"}},
		{Key: "v-local", Class: repo.Virtual, Repositories: []string{local, "go-fed"}},
		{Key: "v-unusable", Class: repo.Virtual, Repositories: []string{"dark", "scoped", "unreadable"}},
		{Key: "npm-remote", Class: repo.Remote, PackageType: repo.NPM},
	} {
		if c.PackageType == "" {
			c.PackageType = repo.Go
		}
		if c.Class == repo.Remote {
			c.URL = "https://proxy.example"
		}
		if err := f.db.Repos().Create(ctx, *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
		if c.Key != "unreadable" {
			readable[c.Key] = accesstest.Target{}
		}
	}
	if err := f.db.Permissions().Create(ctx, accesstest.Permission{
		Name: "reader",
		Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
			Actions: accesstest.Grants{Users: map[string]api.Actions{"reader": api.ActionRead}},
			Targets: readable,
		}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Permissions().Create(ctx, accesstest.Permission{
		Name: "open",
		Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
			Actions: accesstest.Grants{Users: map[string]api.Actions{kernel.AnonymousUser: api.ActionRead}},
			Targets: map[string]accesstest.Target{"open": {}},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	f.service = &source.Service{
		Resolve: func(ctx context.Context, c repo.Config) (artmodel.SourceIdentity, error) {
			return f.db.RemoteCache().Source(ctx, c.Key)
		},
		HTTP: f,
	}
	r := chi.NewRouter()
	r.Use(accesstest.Over(t, f.db).Middleware(t, true, func(r *http.Request) kernel.Principal {
		if name := r.Header.Get("X-Test-User"); name != "" {
			return kernel.Principal{Name: name}
		}
		return kernel.Anonymous
	}))
	pkgroute.Mount(r, pkgroute.Options{
		Store: f.db,
		Items: func() *item.Service { return &item.Service{Store: f.db} },
	}, golanghttp.Protocol(golanghttp.Options{RemoteSources: f.service, Format: format}))
	f.h = r
	return f
}

// Read is the source backend: it answers "<repository> <path>".
func (f *sumDBFixture) Read(_ context.Context, q source.Request, _ source.Permit) (source.Result, error) {
	f.read = append(f.read, q.Repo.Key)
	f.asked = append(f.asked, q.Resource)
	if err := f.fail[q.Repo.Key]; err != nil {
		return source.Result{}, err
	}
	body := q.Repo.Key + " " + q.Resource.Path
	return source.Result{Stream: &source.Stream{
		Body: io.NopCloser(strings.NewReader(body)), Status: http.StatusOK,
		Representation: source.Representation{Size: int64(len(body))},
	}}, nil
}

func (f *sumDBFixture) do(method, key, path, user string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, base+key+path, nil)
	if user != "" {
		r.Header.Set("X-Test-User", user)
	}
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, r)
	return rec
}

func missing(key string) string { return "Repository '" + key + "' does not exist\n" }

// TestAccSumDBVirtual: a virtual answers through its first usable remote
// alone, whatever its patterns say, and never asks a second one.
func TestAccSumDBVirtual(t *testing.T) {
	for _, c := range []struct{ name, key, through string }{
		{"readable", "v", "remote"},
		{"resolution order", "v-second", "second"},
		{"unreadable", "v-unreadable", "remote"},
		{"blacked out", "v-dark", "remote"},
		{"project-scoped", "v-scoped", "remote"},
		{"nested", "v-nested", "remote"},
		{"include pattern", "v-narrow", "narrow"},
		{"include pattern on a remote", "narrow", "narrow"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newSumDBFixture(t, goformat.Settings{})
			if rec := f.do(http.MethodGet, c.key, sumDBPath+"supported", "reader"); rec.Code != http.StatusOK || rec.Body.Len() != 0 {
				t.Fatalf("supported: %d %q, want an empty 200", rec.Code, rec.Body)
			}
			if len(f.read) != 0 {
				t.Fatalf("supported read %v", f.read)
			}
			for _, path := range []string{"latest", sumDBLookup, "tile/8/0/000"} {
				rec := f.do(http.MethodGet, c.key, sumDBPath+path, "reader")
				if want := c.through + " sumdb/sum.golang.org/" + path; rec.Code != http.StatusOK || rec.Body.String() != want {
					t.Errorf("%s: %d %q, want %q", path, rec.Code, rec.Body, want)
				}
			}
			if want := []string{c.through, c.through, c.through}; !slices.Equal(f.read, want) {
				t.Errorf("read through %v, want %v", f.read, want)
			}
			for _, r := range f.asked {
				if !r.SeparateHost || !r.BlackoutOnly || r.NoCacheFile || !r.NoCrossOriginAuth {
					t.Errorf("%s: resource %+v", r.Path, r)
				}
			}
		})
	}
	t.Run("absent", func(t *testing.T) {
		f := newSumDBFixture(t, goformat.Settings{})
		rec := f.do(http.MethodGet, "v-local", sumDBPath+"supported", "reader")
		if rec.Code != http.StatusNotFound || rec.Body.String() != missing("v-local") {
			t.Errorf("%d %q", rec.Code, rec.Body)
		}
	})
	for name, c := range map[string]struct {
		err    error
		status int
	}{
		"unreachable":  {source.ErrUnavailable, http.StatusBadGateway},
		"timed out":    {context.DeadlineExceeded, http.StatusGatewayTimeout},
		"server error": {&source.HTTPError{Status: http.StatusInternalServerError}, http.StatusInternalServerError},
		// The database's own refusal is not the caller's, so it is no 404.
		"refused": {&source.HTTPError{Status: http.StatusForbidden}, http.StatusForbidden},
		"unknown": {kernel.ErrNotFound, http.StatusNotFound},
	} {
		t.Run("failing/"+name, func(t *testing.T) {
			f := newSumDBFixture(t, goformat.Settings{})
			f.fail["remote"] = c.err
			rec := f.do(http.MethodGet, "v", sumDBPath+sumDBLookup, "reader")
			if rec.Code != c.status || rec.Body.String() == missing("v") {
				t.Errorf("%d %q, want %d", rec.Code, rec.Body, c.status)
			}
			if !slices.Equal(f.read, []string{"remote"}) {
				t.Errorf("read through %v, want remote alone", f.read)
			}
		})
	}
}

// TestAccSumDBFillRefused: a caller who may not fill the cache is told so,
// through the remote and through a virtual, and no other remote is asked.
func TestAccSumDBFillRefused(t *testing.T) {
	const at = "sumdb/sum.golang.org/" + sumDBLookup
	for _, c := range []struct {
		name, key, through, user string
		status                   int
		body                     string
	}{
		{
			"remote", "remote", "remote", "reader", http.StatusForbidden,
			"Rejected artifact download request: User reader is not permitted to deploy '" + at +
				"' into 'remote-cache:" + at + "'.\n",
		},
		{
			"virtual", "v", "remote", "reader", http.StatusForbidden,
			"Rejected artifact download request: User reader is not permitted to deploy '" + at +
				"' into 'remote-cache:" + at + "'.\n",
		},
		{"anonymous", "open", "open", "", http.StatusUnauthorized, "Unauthorized\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newSumDBFixture(t, goformat.Settings{})
			f.fail[c.through] = &source.CacheFillDenied{User: c.user, Repo: c.through, Path: at}
			rec := f.do(http.MethodGet, c.key, sumDBPath+sumDBLookup, c.user)
			if rec.Code != c.status || rec.Body.String() != c.body {
				t.Errorf("%d %q, want %d %q", rec.Code, rec.Body, c.status, c.body)
			}
			if !slices.Equal(f.read, []string{c.through}) {
				t.Errorf("read through %v, want %s alone", f.read, c.through)
			}
		})
	}
}

// TestAccSumDBRepositories: every repository that cannot serve the database,
// or that the caller may not read, answers as a missing one does.
func TestAccSumDBRepositories(t *testing.T) {
	f := newSumDBFixture(t, goformat.Settings{})
	paths := []string{sumDBPath + "supported", sumDBPath + sumDBLookup, "/sumdb/other.example/supported"}
	for _, c := range []struct{ name, key, user string }{
		{"missing", "nope", "reader"},
		{"another package type", "npm-remote", "reader"},
		{"local", local, "reader"},
		{"federated", "go-fed", "reader"},
		{"blacked out", "dark", "reader"},
		{"project-scoped", "scoped", "reader"},
		{"unreadable", "unreadable", "reader"},
		{"virtual without a remote", "v-local", "reader"},
		{"virtual without a usable remote", "v-unusable", "reader"},
		{"remote, no permission", "remote", "ghost"},
		{"virtual, no permission", "v", "ghost"},
		{"remote, anonymous", "remote", ""},
		{"virtual, anonymous", "v", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, path := range paths {
				for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodPost} {
					rec := f.do(method, c.key, path, c.user)
					if rec.Code != http.StatusNotFound || rec.Body.String() != missing(c.key) {
						t.Errorf("%s %s: %d %q, want 404 %q", method, path, rec.Code, rec.Body, missing(c.key))
					}
				}
			}
		})
	}
	for _, key := range []string{"remote", "v"} {
		for _, path := range []string{
			"/sumdb/", "/sumdb/other.example/supported", "/sumdb/other.example/latest",
			sumDBPath, sumDBPath + "nothing", sumDBPath + "tile/8/data/000", sumDBPath + "latest/",
			sumDBPath + "latest;a=b", sumDBPath + "lookup/example.com/m",
		} {
			for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
				rec := f.do(method, key, path, "reader")
				want := "artifactweave does not serve " + base + key + path + ".\n"
				if rec.Code != http.StatusNotFound || rec.Body.String() != want {
					t.Errorf("%s %s%s: %d %q, want 404 %q", method, key, path, rec.Code, rec.Body, want)
				}
			}
		}
		for _, method := range []string{http.MethodPut, http.MethodPost, http.MethodDelete} {
			rec := f.do(method, key, sumDBPath+"latest", "reader")
			if rec.Code != http.StatusMethodNotAllowed || !strings.Contains(rec.Body.String(), "Method "+method+" is not allowed on") {
				t.Errorf("%s %s latest: %d %q, want 405", method, key, rec.Code, rec.Body)
			}
		}
	}
	if len(f.read) != 0 {
		t.Errorf("a refused path read %v", f.read)
	}
	// The other reads of a remote stay unserved.
	if rec := f.do(http.MethodGet, "remote", "/"+lib+"/@v/list", "reader"); rec.Code != http.StatusNotImplemented {
		t.Errorf("module read of a remote: %d %q, want 501", rec.Code, rec.Body)
	}
}

func TestAccSumDBHead(t *testing.T) {
	f := newSumDBFixture(t, goformat.Settings{})
	for _, path := range []string{"supported", "latest"} {
		if rec := f.do(http.MethodHead, "remote", sumDBPath+path, "reader"); rec.Code != http.StatusOK || rec.Body.Len() != 0 {
			t.Errorf("%s: %d %q", path, rec.Code, rec.Body)
		}
	}
}

func TestAccSumDBDisabled(t *testing.T) {
	f := newSumDBFixture(t, goformat.Settings{SumDB: goformat.SumDB{Disabled: true}})
	for _, key := range []string{"remote", "v", local} {
		for _, path := range []string{"supported", "latest", sumDBLookup} {
			if rec := f.do(http.MethodGet, key, sumDBPath+path, "reader"); rec.Code != http.StatusNotFound {
				t.Errorf("%s %s: %d %q, want 404", key, path, rec.Code, rec.Body)
			}
		}
	}
	if len(f.read) != 0 {
		t.Errorf("read %v", f.read)
	}
}

// TestAccSumDBAccessLost: access withdrawn while the read runs, or just
// before its answer is written, hides the repository as access never given
// does.
func TestAccSumDBAccessLost(t *testing.T) {
	calls, last := 0, 0
	f := newSumDBFixture(t, goformat.Settings{})
	f.service.Revalidate = func(context.Context, source.Request, source.Permit) error {
		if calls++; last != 0 && calls >= last {
			return source.ErrDenied
		}
		return nil
	}
	if rec := f.do(http.MethodGet, "v", sumDBPath+"latest", "reader"); rec.Code != http.StatusOK {
		t.Fatalf("%d %q", rec.Code, rec.Body)
	}
	// Denied from the first check on, then at the last one alone, which is
	// the delivery's.
	for _, at := range []int{1, calls} {
		calls, last = 0, at
		rec := f.do(http.MethodGet, "v", sumDBPath+"latest", "reader")
		if rec.Code != http.StatusNotFound || rec.Body.String() != missing("v") {
			t.Errorf("denied at check %d: %d %q", at, rec.Code, rec.Body)
		}
	}
}

// TestAccSumDBStoreFault: a store that cannot list the members is a fault,
// not a missing database, which the go command would route around.
func TestAccSumDBStoreFault(t *testing.T) {
	db := inmem.New()
	f := newFixtureOn(t, db, memberFaultStore{Store: db})
	rec := f.do(http.MethodGet, base+"go-virtual"+sumDBPath+"supported", "reader")
	if rec.Code != http.StatusInternalServerError || len(f.faults) != 1 || !errors.Is(f.faults[0], errStore) {
		t.Errorf("%d %q, faults %v", rec.Code, rec.Body, f.faults)
	}
}

// memberFaultStore cannot read go-local, the member of go-virtual.
type memberFaultStore struct{ *inmem.Store }

func (s memberFaultStore) Repos() port.RepoStore { return memberFaultRepos{s.Store.Repos()} }

type memberFaultRepos struct{ port.RepoStore }

func (r memberFaultRepos) Get(ctx context.Context, key string) (repo.Config, error) {
	if key == local {
		return repo.Config{}, errStore
	}
	return r.RepoStore.Get(ctx, key) //nolint:wrapcheck // test double
}
