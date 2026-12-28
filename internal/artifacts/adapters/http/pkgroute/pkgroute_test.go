package pkgroute_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/pkgroute"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/item"
	artmodel "github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/middleware"
)

// testFormat is the test-only protocol: one route per part of the kit.
// It serves generic repositories under /artifactory/api/testfmt and answers
// in the npm envelope, {"error": "..."}, so a test can tell the kit's
// answers from the server's.
func testFormat(sources map[repo.Class]pkgroute.Source) pkgroute.Protocol {
	return pkgroute.Protocol{
		Name:         "testfmt",
		Types:        []repo.PackageType{repo.Generic},
		ErrorProfile: apierror.ProfileNPM,
		Reserved:     []string{"auth", "{repoKey}/reindex"},
		DirectPaths:  []string{"direct/"},
		Sources:      sources,
		Routes: func(r chi.Router, k *pkgroute.Kit) {
			files := func(r *http.Request) (pkgroute.Path, error) {
				return pkgroute.ParsePath(
					strings.TrimPrefix(pkgroute.RequestFrom(r).Rest, "files/"),
				)
			}
			r.Get("/files/*", func(w http.ResponseWriter, r *http.Request) {
				p, err := files(r)
				if err != nil {
					k.Error(w, r, err)
					return
				}
				k.ServeItem(w, r, p.String())
			})
			r.Put("/files/*", func(w http.ResponseWriter, r *http.Request) {
				p, err := files(r)
				if err != nil {
					k.Error(w, r, err)
					return
				}
				k.Deploy(w, r, p.String(), p.Props)
			})
			r.Get("/check/*", func(w http.ResponseWriter, r *http.Request) {
				if k.Require(w, r, chi.URLParam(r, "*"), api.ActionRead) {
					w.WriteHeader(http.StatusNoContent)
				}
			})
			// The package's name as the router saw it, and as ParsePath
			// decodes it.
			r.Get("/pkg/{name}", func(w http.ResponseWriter, r *http.Request) {
				raw := chi.URLParam(r, "name")
				p, err := pkgroute.ParsePath(raw)
				if err != nil {
					k.Error(w, r, err)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"raw": raw, "segments": p.Segments, "repo": pkgroute.RequestFrom(r).Repo.Key,
				})
			})
			r.Get("/direct/*", func(w http.ResponseWriter, r *http.Request) {
				q := pkgroute.RequestFrom(r)
				_, _ = io.WriteString(w, "direct "+q.Repo.Key+" "+q.Rest)
			})
			r.Get("/fault", func(w http.ResponseWriter, r *http.Request) {
				k.Error(w, r, errors.New("boom"))
			})
		},
	}
}

// kitFixture is a router with the test format mounted beside fake JFrog
// operations, over a store with repositories of every class and a few
// grants. A request names its principal in X-Test-User: none, anonymous,
// or a user.
type kitFixture struct {
	h      http.Handler
	db     *inmem.Store
	items  *item.Service
	served []string
	faults []error
	// o are the options the fixture mounted the test format with, for a
	// test that mounts another protocol over the same store.
	o pkgroute.Options
}

const (
	local     = "gen-local"
	federated = "gen-fed"
)

func newKitFixture(t *testing.T, sources map[repo.Class]pkgroute.Source) *kitFixture {
	t.Helper()
	ctx := context.Background()
	db := inmem.New()
	for _, c := range []repo.Config{
		{Key: local, Class: repo.Local},
		{Key: federated, Class: repo.Federated},
		{Key: "gen-remote", Class: repo.Remote, URL: "https://up.example"},
		{Key: "gen-virtual", Class: repo.Virtual, Repositories: []string{local}},
		{Key: "img-local", Class: repo.Local, PackageType: repo.Docker},
	} {
		if err := db.Repos().Create(ctx, *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
	}
	grant := func(name, user, under string, a api.Actions) {
		t.Helper()
		if err := db.Permissions().Create(ctx, accesstest.Permission{
			Name: name,
			Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
				Actions: accesstest.Grants{Users: map[string]api.Actions{user: a}},
				Targets: map[string]accesstest.Target{
					local:     {Include: []string{under + "**"}},
					federated: {Include: []string{under + "**"}},
				},
			}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	grant("reader", "reader", "", api.ActionRead)
	grant("writer", "writer", "work/", api.ActionRead|api.ActionWrite|api.ActionDelete)
	// updater deploys but may not replace what is there.
	grant("updater", "updater", "", api.ActionRead|api.ActionWrite)
	blobs, err := fs.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &kitFixture{db: db, items: &item.Service{Store: db, Blobs: blobs, Formats: ecosystem.For}}
	for _, p := range []string{"a/b.txt", "work/old.txt", "dir/inner.txt"} {
		f.deploy(t, local, p, "content of "+p)
	}
	o := pkgroute.Options{
		Store: db,
		Items: func() *item.Service { return f.items },
		ServeItem: func(w http.ResponseWriter, _ *http.Request, c repo.Config, it artmodel.Item) {
			f.served = append(f.served, c.Key+"/"+it.FullPath())
			_, _ = io.WriteString(w, "served "+it.FullPath())
		},
		ItemError: func(_ context.Context, _ string, err error) error {
			var overwrite *item.OverwriteDeniedError
			switch {
			case errors.Is(err, item.ErrBadChecksum):
				return apierror.New(http.StatusBadRequest, err.Error())
			case errors.As(err, &overwrite):
				return apierror.New(http.StatusForbidden, overwrite.Error())
			}
			return apierror.New(http.StatusInternalServerError, "internal error")
		},
		Fault: func(_ *http.Request, err error) { f.faults = append(f.faults, err) },
	}
	f.o = o
	f.h = f.router(t, o, testFormat(sources))
	return f
}

// router mounts p as the server does, with the JFrog operations the
// reserved paths name registered beside it, and the principal of
// X-Test-User put where the server's middleware puts it.
func (f *kitFixture) router(t *testing.T, o pkgroute.Options, p pkgroute.Protocol) http.Handler {
	t.Helper()
	principalOf := func(r *http.Request) kernel.Principal {
		name := r.Header.Get("X-Test-User")
		if name == kernel.AnonymousUser {
			return kernel.Anonymous
		}
		return kernel.Principal{Name: name}
	}
	authorize := accesstest.Over(t, f.db).Middleware(t, true, principalOf)
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		authorized := authorize(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Header.Get("X-Test-User") == "":
				next.ServeHTTP(w, r)
			case r.Header.Get("X-Test-Unevaluated") != "":
				ctx := kernel.WithPrincipal(r.Context(), principalOf(r))
				next.ServeHTTP(w, r.WithContext(ctx))
			default:
				authorized.ServeHTTP(w, r)
			}
		})
	})
	pkgroute.Mount(r, o, p)
	op := func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "jfrog operation") }
	r.Post("/artifactory/api/testfmt/{repoKey}/reindex", op)
	r.Get("/artifactory/api/testfmt/auth", op)
	return r
}

func (f *kitFixture) deploy(t *testing.T, key, path, body string) {
	t.Helper()
	ctx := context.Background()
	c, err := f.db.Repos().Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.items.Deploy(ctx, item.Deploy{
		Target: item.Target{Repo: c, Path: path}, Body: strings.NewReader(body),
	}); err != nil {
		t.Fatal(err)
	}
}

func (f *kitFixture) do(
	method, path, user, body string,
	headers ...string,
) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if user != "" {
		r.Header.Set("X-Test-User", user)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, r)
	return rec
}

// npmError is the npm envelope's message, which says the kit answered.
func npmError(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Error == "" {
		t.Fatalf("not the protocol's envelope: %d %s", rec.Code, rec.Body)
	}
	return body.Error
}

const base = "/artifactory/api/testfmt/"

func TestAccResolveRepository(t *testing.T) {
	f := newKitFixture(t, nil)
	for _, c := range []struct {
		name, path string
		expected   int
		message    string
	}{
		{"missing", base + "nope/files/a", http.StatusNotFound, "Repository 'nope' does not exist"},
		{"other type", base + "img-local/files/a", http.StatusNotFound, "is not a testfmt repository"},
		{"remote", base + "gen-remote/files/a", http.StatusNotImplemented, "is a remote repository"},
		{"virtual", base + "gen-virtual/files/a", http.StatusNotImplemented, "is a virtual repository"},
		{"no route", base + local + "/nowhere", http.StatusNotFound, "not found: GET"},
		{"bare key", base + local, http.StatusNotFound, "not found: GET"},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec := f.do(http.MethodGet, c.path, "reader", "")
			if rec.Code != c.expected {
				t.Fatalf("status %d, want %d: %s", rec.Code, c.expected, rec.Body)
			}
			if msg := npmError(t, rec); !strings.Contains(msg, c.message) {
				t.Fatalf("message %q, want it to contain %q", msg, c.message)
			}
		})
	}
	rec := f.do(http.MethodDelete, base+local+"/check/x", "reader", "")
	if rec.Code != http.StatusMethodNotAllowed || !strings.Contains(npmError(t, rec), "DELETE") {
		t.Fatalf("method no route serves: %d %s", rec.Code, rec.Body)
	}
	// A federated repository holds its own items, as a local one does.
	f.deploy(t, federated, "fed.txt", "fed")
	rec = f.do(http.MethodGet, base+federated+"/files/fed.txt", "reader", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("federated: %d %s", rec.Code, rec.Body)
	}
}

// The JFrog operations at fixed literals beside the protocol keep their
// methods; any other method answers 405 from the kit rather than being
// read as a package path.
func TestAccReservedOperations(t *testing.T) {
	f := newKitFixture(t, nil)
	for _, c := range []struct {
		method, path string
		expected     int
	}{
		{http.MethodPost, base + local + "/reindex", http.StatusOK},
		{http.MethodGet, base + local + "/reindex", http.StatusMethodNotAllowed},
		{http.MethodGet, base + "auth", http.StatusOK},
		{http.MethodPut, base + "auth", http.StatusMethodNotAllowed},
		// A repository called auth is still a repository.
		{http.MethodGet, base + "auth/files/a", http.StatusNotFound},
	} {
		rec := f.do(c.method, c.path, "reader", "")
		if rec.Code != c.expected {
			t.Errorf(
				"%s %s: status %d, want %d: %s",
				c.method,
				c.path,
				rec.Code,
				c.expected,
				rec.Body,
			)
		}
		if c.expected == http.StatusOK && rec.Body.String() != "jfrog operation" {
			t.Errorf("%s %s reached %q, not the operation", c.method, c.path, rec.Body)
		}
		// The operation's 405 is in its own envelope, not the protocol's.
		if c.expected == http.StatusMethodNotAllowed &&
			!strings.HasPrefix(rec.Body.String(), `{"errors":[`) {
			t.Errorf("%s %s: 405 not in the Artifactory envelope: %s", c.method, c.path, rec.Body)
		}
	}
}

// TestAccDirectPaths: a direct path reaches the protocol in a repository of a
// MemberOnly class, whose other paths stay unserved, and a repository the
// protocol cannot serve answers there as a missing one.
func TestAccDirectPaths(t *testing.T) {
	f := newKitFixture(t, nil)
	p := testFormat(map[repo.Class]pkgroute.Source{
		repo.Local: pkgroute.Local{}, repo.Remote: pkgroute.Local{},
	})
	p.MemberOnly = []repo.Class{repo.Remote}
	f.h = f.router(t, f.o, p)
	for _, path := range []string{local + "/direct/a", "gen-remote/direct/a"} {
		rec := f.do(http.MethodGet, base+path, "reader", "")
		want := "direct " + strings.Replace(path, "/", " ", 1)
		if rec.Code != http.StatusOK || rec.Body.String() != want {
			t.Errorf("%s: %d %s, want 200 %s", path, rec.Code, rec.Body, want)
		}
	}
	// A missing one, one of another type, and one of a class with no source.
	for _, key := range []string{"nope", "img-local", "gen-virtual"} {
		rec := f.do(http.MethodGet, base+key+"/direct/a", "reader", "")
		if want := "Repository '" + key + "' does not exist"; rec.Code != http.StatusNotFound ||
			npmError(t, rec) != want {
			t.Errorf("%s: %d %s, want 404 %s", key, rec.Code, rec.Body, want)
		}
	}
	for path, message := range map[string]string{
		"gen-remote/files/a":   "is a remote repository",
		"gen-remote/direct":    "is a remote repository",
		"gen-virtual/directly": "is a virtual repository",
	} {
		rec := f.do(http.MethodGet, base+path, "reader", "")
		if rec.Code != http.StatusNotImplemented || !strings.Contains(npmError(t, rec), message) {
			t.Errorf("%s: %d %s, want 501 %s", path, rec.Code, rec.Body, message)
		}
	}
}

func TestAccDB(t *testing.T) {
	db := inmem.New()
	var got pkgroute.Store
	r := chi.NewRouter()
	pkgroute.Mount(r, pkgroute.Options{Store: db}, pkgroute.Protocol{
		Name: "dbfmt", Types: []repo.PackageType{repo.Generic},
		Routes: func(_ chi.Router, k *pkgroute.Kit) { got = k.DB() },
	})
	if got != db {
		t.Fatalf("DB() = %v, want the kit's store", got)
	}
}

func TestAccRequire(t *testing.T) {
	f := newKitFixture(t, nil)
	path := base + local + "/check/a/b.txt"
	for _, c := range []struct {
		user        string
		unevaluated bool
		expected    int
	}{
		{"reader", false, http.StatusNoContent},
		{"writer", false, http.StatusForbidden},
		{"nobody", false, http.StatusForbidden},
		{kernel.AnonymousUser, false, http.StatusUnauthorized},
		{"", false, http.StatusUnauthorized},
		// Permissions the middleware never evaluated grant nothing.
		{"reader", true, http.StatusForbidden},
	} {
		var headers []string
		if c.unevaluated {
			headers = []string{"X-Test-Unevaluated", "1"}
		}
		rec := f.do(http.MethodGet, path, c.user, "", headers...)
		if rec.Code != c.expected {
			t.Errorf("%q (unevaluated %v): status %d, want %d: %s",
				c.user, c.unevaluated, rec.Code, c.expected, rec.Body)
		}
		if rec.Code == http.StatusUnauthorized && rec.Header().Get("WWW-Authenticate") == "" {
			t.Errorf("%q: 401 without a challenge", c.user)
		}
	}
}

func TestAccServeItem(t *testing.T) {
	f := newKitFixture(t, nil)
	rec := f.do(http.MethodGet, base+local+"/files/a/b.txt", "reader", "")
	if rec.Code != http.StatusOK || rec.Body.String() != "served a/b.txt" {
		t.Fatalf("download: %d %s", rec.Code, rec.Body)
	}
	if len(f.served) != 1 || f.served[0] != local+"/a/b.txt" {
		t.Fatalf("served %v", f.served)
	}
	for _, c := range []struct {
		path, user string
		expected   int
	}{
		{"/files/a/missing.txt", "reader", http.StatusNotFound},
		{"/files/dir", "reader", http.StatusNotFound},
		// Refused before the lookup: a missing file is refused as an
		// existing one is.
		{"/files/a/b.txt", "nobody", http.StatusForbidden},
		{"/files/a/missing.txt", "nobody", http.StatusForbidden},
		{"/files/a/b.txt", "", http.StatusUnauthorized},
		{"/files/a/b.txt;=v", "reader", http.StatusBadRequest},
	} {
		rec := f.do(http.MethodGet, base+local+c.path, c.user, "")
		if rec.Code != c.expected {
			t.Errorf(
				"%s as %q: status %d, want %d: %s",
				c.path,
				c.user,
				rec.Code,
				c.expected,
				rec.Body,
			)
		}
		npmError(t, rec)
	}
	if len(f.served) != 1 {
		t.Fatalf("a refused or missing download was served: %v", f.served)
	}
}

// failingSource fails every lookup, as a broken store would.
type failingSource struct{}

func (failingSource) Item(
	context.Context,
	pkgroute.Store,
	repo.Config,
	string,
) (pkgroute.Found, error) {
	return pkgroute.Found{}, errors.New("source down")
}

// A Source serves a class the protocol opts into; its failure is a fault
// that reaches the access log, never the client.
func TestAccSourceSeam(t *testing.T) {
	f := newKitFixture(t, map[repo.Class]pkgroute.Source{
		repo.Local: pkgroute.Local{}, repo.Remote: failingSource{},
	})
	rec := f.do(http.MethodGet, base+"gen-remote/files/a", "admin", "")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("remote without a grant: %d %s", rec.Code, rec.Body)
	}
	if err := f.db.Permissions().Create(context.Background(), accesstest.Permission{
		Name: "remote-reader",
		Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
			Actions: accesstest.Grants{Users: map[string]api.Actions{"reader": api.ActionRead}},
			Targets: map[string]accesstest.Target{"gen-remote": {Include: []string{"**"}}},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	rec = f.do(http.MethodGet, base+"gen-remote/files/a", "reader", "")
	if rec.Code != http.StatusInternalServerError || len(f.faults) != 1 ||
		strings.Contains(rec.Body.String(), "source down") {
		t.Fatalf("source failure: %d %s, faults %v", rec.Code, rec.Body, f.faults)
	}
	// Federated is no longer served once the protocol names its classes.
	rec = f.do(http.MethodGet, base+federated+"/files/a", "reader", "")
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("federated: %d %s", rec.Code, rec.Body)
	}
	rec = f.do(http.MethodGet, base+local+"/fault", "reader", "")
	if rec.Code != http.StatusInternalServerError || len(f.faults) != 2 {
		t.Fatalf("fault: %d %s, faults %v", rec.Code, rec.Body, f.faults)
	}
}

type deployWriter struct {
	*httptest.ResponseRecorder
	armed bool
}

func (w *deployWriter) SetReadDeadline(when time.Time) error {
	w.armed = w.armed || !when.IsZero()
	return nil
}

func TestAccDeployExemptsStoredContent(t *testing.T) {
	f := newKitFixture(t, nil)
	const path = base + local + "/files/work/new.txt"
	const data = "hello"
	r := httptest.NewRequest(http.MethodPut, path, strings.NewReader(data))
	r.Header.Set("X-Test-User", "writer")
	w := &deployWriter{ResponseRecorder: httptest.NewRecorder()}
	middleware.BodyDeadline(time.Second)(f.h).ServeHTTP(w, r)
	if w.armed || w.Code != http.StatusCreated {
		t.Fatalf("deploy status %d, armed deadline %t", w.Code, w.armed)
	}
	it, err := f.db.Items().Get(t.Context(), local, false, "work/new.txt")
	if err != nil {
		t.Fatal(err)
	}
	stored, _, err := f.items.Blobs.Open(t.Context(), it.Actual.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	defer stored.Close()
	if got, err := io.ReadAll(stored); err != nil || string(got) != data {
		t.Fatalf("readback %q, error %v", got, err)
	}
}

func TestAccDeploy(t *testing.T) {
	f := newKitFixture(t, nil)
	rec := f.do(http.MethodPut, base+local+"/files/work/new.txt;k=a,b;m=1", "writer", "hello",
		"X-Checksum-Sha1", "aaf4c61ddcc5e8a2dabede0f3b482cd9aea9434d")
	if rec.Code != http.StatusCreated || rec.Body.Len() != 0 {
		t.Fatalf("deploy: %d %s", rec.Code, rec.Body)
	}
	const helloSHA256 = "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824"
	if got := rec.Header().Get("X-Checksum-Sha256"); got != helloSHA256 {
		t.Fatalf("X-Checksum-Sha256 %q", got)
	}
	if rec.Header().Get("X-Checksum-Sha1") == "" || rec.Header().Get("X-Checksum-Md5") == "" {
		t.Fatalf("checksum headers %v", rec.Header())
	}
	ctx := context.Background()
	it, err := f.db.Items().Get(ctx, local, false, "work/new.txt")
	if err != nil {
		t.Fatal(err)
	}
	props, err := f.db.Items().Properties(ctx, it.ID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(props["k"], ",") != "a,b" || strings.Join(props["m"], ",") != "1" {
		t.Fatalf("properties %v", props)
	}
	if it.CreatedBy != "writer" {
		t.Fatalf("created by %q", it.CreatedBy)
	}
	for _, c := range []struct {
		path, user string
		headers    []string
		expected   int
	}{
		// Outside writer's grant.
		{"/files/a/new.txt", "writer", nil, http.StatusForbidden},
		{"/files/a/new.txt", "", nil, http.StatusUnauthorized},
		{"/files/a/new.txt", kernel.AnonymousUser, nil, http.StatusUnauthorized},
		// Replacing a file needs Delete, which updater lacks.
		{"/files/a/b.txt", "updater", nil, http.StatusForbidden},
		{"/files/a/fresh.txt", "updater", nil, http.StatusCreated},
		// writer may replace its own.
		{"/files/work/old.txt", "writer", nil, http.StatusCreated},
		// The item service's refusal keeps its status.
		{"/files/work/bad.txt", "writer", []string{"X-Checksum-Sha1", "zz"}, http.StatusBadRequest},
		{"/files/work/bad.txt;=v", "writer", nil, http.StatusBadRequest},
	} {
		rec := f.do(http.MethodPut, base+local+c.path, c.user, "body", c.headers...)
		if rec.Code != c.expected {
			t.Errorf(
				"%s as %q: status %d, want %d: %s",
				c.path,
				c.user,
				rec.Code,
				c.expected,
				rec.Body,
			)
		}
	}
	// The refused overwrite reaches the server's mapping (ItemError) as the
	// item service's own refusal, naming the file and the caller, and is
	// answered in the protocol's envelope; the file is left as it was.
	rec = f.do(http.MethodPut, base+local+"/files/a/b.txt", "updater", "other")
	const refused = "Artifact deletion error: Not enough permissions to delete/overwrite all artifacts " +
		"under 'gen-local/a/b.txt' (user: 'updater' needs DELETE permission)."
	if got := npmError(t, rec); rec.Code != http.StatusForbidden || got != refused {
		t.Fatalf("refused overwrite: %d %q", rec.Code, got)
	}
	if it, err := f.db.Items().Get(ctx, local, false, "a/b.txt"); err != nil ||
		it.ModifiedBy == "updater" {
		t.Fatalf("the refused overwrite stored %+v %v", it, err)
	}
}

// failingItems fails reading items, so a deploy cannot tell whether it
// replaces a file.
type failingItems struct{ port.ItemStore }

func (failingItems) Get(context.Context, string, bool, string) (artmodel.Item, error) {
	return artmodel.Item{}, errors.New("items down")
}

type failingStore struct{ *inmem.Store }

func (s failingStore) Items() port.ItemStore { return failingItems{s.Store.Items()} }

func TestAccDeployStoreFailure(t *testing.T) {
	f := newKitFixture(t, nil)
	o := pkgroute.Options{
		Store: failingStore{f.db},
		Items: func() *item.Service { return f.items },
		Fault: func(_ *http.Request, err error) { f.faults = append(f.faults, err) },
	}
	f.h = f.router(t, o, testFormat(nil))
	rec := f.do(http.MethodPut, base+local+"/files/work/x.txt", "writer", "x")
	if rec.Code != http.StatusInternalServerError || len(f.faults) != 1 {
		t.Fatalf("store failure: %d %s, faults %v", rec.Code, rec.Body, f.faults)
	}
}

// A repository the store fails to read is a fault, and a kit without a
// store answers as the server's handlers do without one.
func TestAccRepositoryLookupFailures(t *testing.T) {
	f := newKitFixture(t, nil)
	f.h = f.router(t, pkgroute.Options{
		Store: brokenRepos{f.db},
		Fault: func(_ *http.Request, err error) { f.faults = append(f.faults, err) },
	}, testFormat(nil))
	rec := f.do(http.MethodGet, base+local+"/files/a", "reader", "")
	if rec.Code != http.StatusInternalServerError || len(f.faults) != 1 {
		t.Fatalf("broken repositories: %d %s", rec.Code, rec.Body)
	}
	f.h = f.router(t, pkgroute.Options{}, testFormat(nil))
	rec = f.do(http.MethodGet, base+local+"/files/a", "reader", "")
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("no store: %d %s", rec.Code, rec.Body)
	}
}

type brokenRepoStore struct{ port.RepoStore }

func (brokenRepoStore) Get(context.Context, string) (repo.Config, error) {
	return repo.Config{}, errors.New("repos down")
}

type brokenRepos struct{ *inmem.Store }

func (s brokenRepos) Repos() port.RepoStore { return brokenRepoStore{s.Store.Repos()} }

// npm addresses a scoped package as "@scope%2fname": chi matches the
// escaped path, so the name reaches the handler as one parameter, and
// ParsePath keeps its slash inside the one segment.
func TestAccEncodedSlash(t *testing.T) {
	f := newKitFixture(t, nil)
	rec := f.do(http.MethodGet, base+local+"/pkg/@scope%2fname", "reader", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var got struct {
		Raw      string   `json:"raw"`
		Segments []string `json:"segments"`
		Repo     string   `json:"repo"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Raw != "@scope%2fname" || len(got.Segments) != 1 || got.Segments[0] != "@scope/name" ||
		got.Repo != local {
		t.Fatalf("%+v", got)
	}
	// Unencoded, the slash is a second segment, which this route does not
	// match.
	rec = f.do(http.MethodGet, base+local+"/pkg/@scope/name", "reader", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unencoded: %d %s", rec.Code, rec.Body)
	}
}

// A signed URL authorizes the bytes whose digest was checked. Replacing
// the path between validation and serving must not select the new blob.
func TestAccServeFoundKeepsVerifiedSnapshot(t *testing.T) {
	f := newKitFixture(t, nil)
	var verified artmodel.Item
	p := testFormat(nil)
	p.Routes = func(r chi.Router, k *pkgroute.Kit) {
		r.Get("/snapshot", func(w http.ResponseWriter, r *http.Request) {
			found, err := k.DownloadItem(r, "a/b.txt")
			if err != nil {
				t.Fatal(err)
			}
			verified = found.Item
			f.deploy(t, local, "a/b.txt", "changed after verification")
			k.ServeFound(w, r, found)
		})
	}
	o := f.o
	o.ServeItem = func(w http.ResponseWriter, _ *http.Request, _ repo.Config, it artmodel.Item) {
		if it.Actual.SHA256 != verified.Actual.SHA256 {
			t.Fatal("served replacement bytes")
		}
		w.WriteHeader(http.StatusNoContent)
	}
	f.h = f.router(t, o, p)
	if w := f.do(
		http.MethodGet,
		"/artifactory/api/testfmt/"+local+"/snapshot",
		"reader",
		"",
	); w.Code != 204 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w := f.do(
		http.MethodGet,
		"/artifactory/api/testfmt/"+local+"/snapshot",
		"nobody",
		"",
	); w.Code != 403 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}
