package projectsource

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/model"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/port"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/baseurl"
)

func sourceRequest(t *testing.T, ctx context.Context, method, path string) *http.Request {
	t.Helper()
	r, err := http.NewRequestWithContext(ctx, method, remote.ProjectSourceBase+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Authorization", "Basic c2VjcmV0")
	r.Header.Set(remote.OriginatedHeader, "elsewhere")
	r.Header.Set("Accept", "application/json")
	return r
}

// newTransport is the in-process transport and the binding of its router,
// which the module root keeps (Module.SetProjectSourceHandler).
func newTransport() (projectTransport, func(http.Handler)) {
	var handler atomic.Pointer[http.Handler]
	return projectTransport{handler: handler.Load}, func(h http.Handler) { handler.Store(&h) }
}

// newSource is a Source over st and the access contracts, bound to the
// caller authority of artifacts/core/remote as the module root binds it.
func newSource(st remote.AuthorityStore, access accessapi.API) Source {
	shares := Shares{Projects: access.Projects, Store: st}
	authority := &remote.Authority{Access: access, Store: st, Narrow: shares.Narrow, CheckShare: shares.Check}
	return Source{Shares: shares, Caller: authority.SourceCaller}
}

func admittedRead() source.ProjectRead {
	on := true
	return source.ProjectRead{
		Consumer: repo.Config{Key: "beta-npm", Class: repo.Remote, ProjectKey: "beta", ProjectScopedReadUpstream: &on, UpstreamRepoKey: "alpha-npm"},
		Producer: accessapi.Repo{Key: "alpha-npm", Class: "local"},
		Mode:     "READ_ONLY_PROXIED", Revision: "r", Subject: kernel.Principal{Name: "bob"},
		Access: &accessapitest.Decider{Admin: true},
	}
}

// TestUnitProjectTransportRunsTheSharedRepositorysRoute holds owner
// decisions 1 and 9: the inner request reaches the router as the caller,
// with the narrowed decider, without the outer credential or origin
// markers, with the base URL override and streaming asked for, and its
// answer streams back.
func TestUnitProjectTransportRunsTheSharedRepositorysRoute(t *testing.T) {
	tr, bind := newTransport()
	ctx := source.WithProjectRead(context.Background(), admittedRead())
	if _, err := tr.RoundTrip(sourceRequest(t, ctx, http.MethodGet, "/artifactory/api/npm/alpha-npm/pkg")); !errors.Is(err, source.ErrUnavailable) {
		t.Fatalf("no router bound: %v", err)
	}
	bind(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, d, ok := accessapi.InternalCaller(r.Context())
		in, admitted := source.IncomingRead(r.Context())
		switch {
		case !ok || p.Name != "bob" || d.IsAdmin() || !admitted || in.Consumer.Key != "beta-npm":
			http.Error(w, "caller", http.StatusTeapot)
		case r.Header.Get("Authorization") != "" || r.Header.Get(remote.OriginatedHeader) != "" ||
			r.Header.Get(baseurl.OverrideHeader) != remote.ProjectSourceBase ||
			r.Header.Get("X-JFrog-Download-Redirect-To") != "None" || r.Header.Get("Accept") != "application/json":
			http.Error(w, "headers", http.StatusTeapot)
		case r.URL.Path != "/artifactory/api/npm/alpha-npm/pkg" || r.URL.RawQuery != "q=1" || r.RequestURI != "/artifactory/api/npm/alpha-npm/pkg?q=1":
			http.Error(w, "url", http.StatusTeapot)
		default:
			w.Header().Set("Content-Length", "5")
			_, _ = io.WriteString(w, "he")
			w.(http.Flusher).Flush()
			_, _ = io.WriteString(w, "llo")
		}
	}))
	res, err := tr.RoundTrip(sourceRequest(t, ctx, http.MethodGet, "/artifactory/api/npm/alpha-npm/pkg?q=1"))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK || string(body) != "hello" || res.ContentLength != 5 {
		t.Fatalf("answer %d %q %d", res.StatusCode, body, res.ContentLength)
	}
	res, err = tr.RoundTrip(sourceRequest(t, ctx, http.MethodHead, "/artifactory/api/npm/alpha-npm/pkg?q=1"))
	if err != nil || res.ContentLength != 5 {
		t.Fatalf("HEAD: %v %+v", err, res)
	}
	_ = res.Body.Close()

	for name, r := range map[string]*http.Request{
		"no admitted read": sourceRequest(t, context.Background(), http.MethodGet, "/artifactory/x"),
		"a write":          sourceRequest(t, ctx, http.MethodPut, "/artifactory/x"),
	} {
		if _, err := tr.RoundTrip(r); !errors.Is(err, errNoProjectRead) {
			t.Errorf("%s: %v", name, err)
		}
	}
	other, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://elsewhere.example/artifactory/x", nil)
	if _, err := tr.RoundTrip(other); !errors.Is(err, errNoProjectRead) {
		t.Errorf("another host: %v", err)
	}
}

// TestUnitProjectTransportSendsOnlyAReadOnlyQuery holds projectQueries: the
// Git LFS batch and the gallery query of a remote of that type are sent
// with their bodies, at the shared repository's root only; any other POST,
// and an oversized body, is refused before the router runs.
func TestUnitProjectTransportSendsOnlyAReadOnlyQuery(t *testing.T) {
	tr, bind := newTransport()
	bind(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodPost || r.ContentLength != int64(len(body)) {
			http.Error(w, "body", http.StatusTeapot)
			return
		}
		_, _ = w.Write(body)
	}))
	read := func(typ repo.PackageType) context.Context {
		rd := admittedRead()
		rd.Consumer.PackageType = typ
		return source.WithProjectRead(context.Background(), rd)
	}
	post := func(ctx context.Context, path, body string) (*http.Response, error) {
		r, err := http.NewRequestWithContext(ctx, http.MethodPost, remote.ProjectSourceBase+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		return tr.RoundTrip(r)
	}
	for typ, path := range map[repo.PackageType]string{
		repo.GitLFS:             "/artifactory/api/lfs/alpha-npm/objects/batch",
		repo.AIEditorExtensions: "/artifactory/api/aieditorextensions/alpha-npm/_apis/public/gallery/extensionquery",
	} {
		res, err := post(read(typ), path, `{"operation":"download"}`)
		if err != nil {
			t.Fatalf("%s: %v", typ, err)
		}
		body, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusOK || string(body) != `{"operation":"download"}` {
			t.Fatalf("%s: %d %q", typ, res.StatusCode, body)
		}
	}
	for name, call := range map[string]struct {
		typ        repo.PackageType
		path, body string
	}{
		"another type":          {repo.NPM, "/artifactory/api/npm/alpha-npm/objects/batch", "{}"},
		"another path":          {repo.GitLFS, "/artifactory/api/lfs/alpha-npm/locks/verify", "{}"},
		"another repository":    {repo.GitLFS, "/artifactory/api/lfs/other/objects/batch", "{}"},
		"a body past the bound": {repo.GitLFS, "/artifactory/api/lfs/alpha-npm/objects/batch", strings.Repeat("x", maxProjectQuery+1)},
	} {
		if _, err := post(read(call.typ), call.path, call.body); !errors.Is(err, errNoProjectRead) {
			t.Errorf("%s: %v", name, err)
		}
	}
	r, _ := http.NewRequestWithContext(read(repo.GitLFS), http.MethodPost,
		remote.ProjectSourceBase+"/artifactory/api/lfs/alpha-npm/objects/batch", io.NopCloser(failingReader{}))
	if _, err := tr.RoundTrip(r); err == nil || errors.Is(err, errNoProjectRead) {
		t.Errorf("an unreadable body: %v", err)
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("unreadable") }

func TestUnitProjectTransportEndsWithItsHandler(t *testing.T) {
	tr, bind := newTransport()
	ctx := source.WithProjectRead(context.Background(), admittedRead())

	// A handler that panics ends the body with an error.
	bind(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "part")
		panic("boom")
	}))
	res, err := tr.RoundTrip(sourceRequest(t, ctx, http.MethodGet, "/artifactory/x"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(res.Body); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("panicking handler: %v", err)
	}
	_ = res.Body.Close()

	// A handler that writes nothing answers 200 with an empty body; one
	// that sends a 1xx first is answered by its final status.
	bind(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/artifactory/early" {
			w.WriteHeader(http.StatusContinue)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	for path, want := range map[string]int{"/artifactory/empty": 200, "/artifactory/early": 404} {
		res, err := tr.RoundTrip(sourceRequest(t, ctx, http.MethodGet, path))
		if err != nil || res.StatusCode != want {
			t.Fatalf("%s: %v %+v", path, err, res)
		}
		_ = res.Body.Close()
	}

	// A caller that leaves before the answer starts ends the inner request.
	started, finished := make(chan struct{}), make(chan struct{})
	bind(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
		close(finished)
	}))
	cctx, cancel := context.WithCancel(ctx)
	go func() { <-started; cancel() }()
	if _, err := tr.RoundTrip(sourceRequest(t, cctx, http.MethodGet, "/artifactory/slow")); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: %v", err)
	}
	<-finished

	// The same when the handler it ends has started its answer first, the
	// 200 the transport gives one that wrote nothing.
	cctx, cancel = context.WithCancel(ctx)
	defer cancel()
	bind(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		cancel()
		w.WriteHeader(http.StatusOK)
	}))
	if res, err := tr.RoundTrip(sourceRequest(t, cctx, http.MethodGet, "/artifactory/left")); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled as the answer started: %+v, %v", res, err)
	}

	// A caller that leaves within the body does not read it as complete.
	cctx, cancel = context.WithCancel(ctx)
	defer cancel()
	bind(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "part")
		<-r.Context().Done()
	}))
	res, err = tr.RoundTrip(sourceRequest(t, cctx, http.MethodGet, "/artifactory/part"))
	if err != nil {
		t.Fatal(err)
	}
	part := make([]byte, len("part"))
	if _, err := io.ReadFull(res.Body, part); err != nil || string(part) != "part" {
		t.Fatalf("the part sent: %q, %v", part, err)
	}
	cancel()
	if _, err := io.ReadAll(res.Body); !errors.Is(err, context.Canceled) {
		t.Fatalf("the rest of a cancelled body: %v, want the cancellation", err)
	}
	_ = res.Body.Close()
}

// TestUnitProjectShareChecks holds owner decision 5's refusals and the
// revision fences of a project-scoped remote's read: a remote whose
// project lost its share, or whose shared repository is gone or no longer
// connectable, is refused, and a share made again supersedes a read
// admitted under the old one.
func TestUnitProjectShareChecks(t *testing.T) {
	ctx := context.Background()
	st := inmem.New()
	for _, c := range []repo.Config{
		{Key: "alpha-npm", Class: repo.Local, PackageType: repo.NPM, ProjectKey: "alpha"},
		{Key: "alpha-maven", Class: repo.Local, PackageType: repo.Maven, ProjectKey: "alpha"},
	} {
		if err := st.Repos().Create(ctx, *repo.Defaults(&c)); err != nil {
			t.Fatal(err)
		}
	}
	projects := &accessapitest.Projects{
		Projects:  map[string]accessapitest.Project{"alpha": {}, "beta": {}},
		Shares:    map[string][]string{"alpha-npm": {"beta"}, "alpha-maven": {"beta"}, "absent": {"beta"}},
		Modes:     map[string]string{"alpha-npm": "READ_ONLY_PROXIED", "absent": "READ_ONLY_PROXIED"},
		Revisions: map[string]string{"alpha-npm": "r"},
	}
	m := newSource(st, accessapi.API{Projects: projects})
	read := admittedRead()
	if _, _, err := m.Shares.Current(ctx, read.Consumer); err != nil {
		t.Fatalf("connected: %v", err)
	}
	for name, c := range map[string]repo.Config{
		"no project":         {Key: "x", Class: repo.Remote, UpstreamRepoKey: "alpha-npm"},
		"not shared":         {Key: "x", Class: repo.Remote, ProjectKey: "gamma", UpstreamRepoKey: "alpha-npm"},
		"shared directly":    {Key: "x", Class: repo.Remote, ProjectKey: "beta", PackageType: repo.Maven, UpstreamRepoKey: "alpha-maven"},
		"source gone":        {Key: "x", Class: repo.Remote, ProjectKey: "beta", UpstreamRepoKey: "absent"},
		"other package type": {Key: "x", Class: repo.Remote, ProjectKey: "beta", PackageType: repo.Maven, UpstreamRepoKey: "alpha-npm"},
	} {
		if _, _, err := m.Shares.Current(ctx, c); !errors.Is(err, source.ErrDenied) {
			t.Errorf("%s: %v", name, err)
		}
	}
	permit := source.Permit{}
	q := source.Request{Repo: read.Consumer}
	if err := m.Shares.Check(ctx, q, permit); err != nil {
		t.Fatalf("current share: %v", err)
	}
	if err := m.Shares.Check(ctx, source.Request{Repo: repo.Config{Key: "plain", Class: repo.Remote}}, permit); err != nil {
		t.Fatalf("an ordinary remote: %v", err)
	}

	// The incoming read's own checks.
	in := source.WithIncomingRead(ctx, read)
	d := &accessapitest.Decider{Admin: true}
	if got, err := m.Shares.Narrow(ctx, read.Subject, d); err != nil || got != accessapi.Decider(d) {
		t.Fatalf("outside an in-process read: %v %v", got, err)
	}
	if got, err := m.Shares.Narrow(in, read.Subject, d); err != nil || got.IsAdmin() {
		t.Fatalf("narrowed: %v %v", got, err)
	}
	if _, err := m.Shares.Narrow(in, kernel.Principal{Name: "eve"}, d); !errors.Is(err, source.ErrDenied) {
		t.Fatalf("another caller: %v", err)
	}
	projects.Revisions["alpha-npm"] = "r2"
	if _, err := m.Shares.Narrow(in, read.Subject, d); !errors.Is(err, source.ErrSuperseded) {
		t.Fatalf("a share made again: %v", err)
	}
	delete(projects.Shares, "alpha-npm")
	if _, err := m.Shares.Narrow(in, read.Subject, d); !errors.Is(err, source.ErrDenied) {
		t.Fatalf("an unshared read: %v", err)
	}

	// No caller, or a read that returns to a remote it came through.
	if _, err := m.Read(ctx, q); !errors.Is(err, source.ErrDenied) {
		t.Fatalf("no caller: %v", err)
	}
	loop := read
	loop.Chain = []string{"beta-npm"}
	looped := kernel.WithPrincipal(source.WithIncomingRead(ctx, loop), read.Subject)
	if _, err := m.Read(looped, q); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("a loop: %v", err)
	}

	// The revision folds the incarnations of the shared repository and the
	// projects; a shared repository that is gone has none.
	if _, _, err := m.Transport(ctx, repo.Config{UpstreamRepoKey: "absent"}); err == nil {
		t.Fatal("a missing shared repository has a revision")
	}
}

// shareFailStore fails reading the repository named get, and the remote
// source identity of every repository when source is set.
type shareFailStore struct {
	*inmem.Store
	get    string
	source bool
}

var errShareStore = errors.New("share store failure")

func (s shareFailStore) Repos() port.RepoStore {
	return shareFailRepos{RepoStore: s.Store.Repos(), get: s.get}
}

func (s shareFailStore) RemoteCache() port.RemoteCacheStore {
	if s.source {
		return shareFailCache{s.Store.RemoteCache()}
	}
	return s.Store.RemoteCache()
}

type shareFailRepos struct {
	port.RepoStore
	get string
}

func (r shareFailRepos) Get(ctx context.Context, key string) (repo.Config, error) {
	if key == r.get {
		return repo.Config{}, errShareStore
	}
	return r.RepoStore.Get(ctx, key) //nolint:wrapcheck // a test double
}

type shareFailCache struct{ port.RemoteCacheStore }

func (shareFailCache) Source(context.Context, string) (model.SourceIdentity, error) {
	return model.SourceIdentity{}, errShareStore
}

func (shareFailCache) PeekState(context.Context, string) (model.RemoteSourceState, error) {
	return model.RemoteSourceState{}, errShareStore
}

// TestUnitProjectSourceFailures: a store or projects failure while a
// project-scoped read is admitted or its revision is built is the server's
// error, not a refusal, and the revision folds both projects'
// incarnations when the access module is there.
func TestUnitProjectSourceFailures(t *testing.T) {
	ctx := context.Background()
	st := inmem.New()
	if err := st.Repos().Create(ctx, *repo.Defaults(&repo.Config{Key: "alpha-npm", Class: repo.Local, PackageType: repo.NPM, ProjectKey: "alpha"})); err != nil {
		t.Fatal(err)
	}
	read := admittedRead()
	fake := &accessapitest.Projects{
		Projects: map[string]accessapitest.Project{"alpha": {}, "beta": {}},
		Shares:   map[string][]string{"alpha-npm": {"beta"}},
		Modes:    map[string]string{"alpha-npm": "READ_ONLY_PROXIED"},
	}
	for name, m := range map[string]Source{
		"share read":      newSource(st, accessapi.API{Projects: &accessapitest.Projects{Err: errShareStore}}),
		"repository read": newSource(shareFailStore{Store: st, get: "alpha-npm"}, accessapi.API{Projects: fake}),
	} {
		if _, _, err := m.Shares.Current(ctx, read.Consumer); !errors.Is(err, errShareStore) {
			t.Errorf("%s: %v", name, err)
		}
	}

	// Without the access module the revision is the shared repository's
	// own; with it, both projects' incarnations are part of it.
	bare := newSource(st, accessapi.API{})
	_, alone, err := bare.Transport(ctx, read.Consumer)
	if err != nil {
		t.Fatal(err)
	}
	fake.IncarnationFunc = func(_ context.Context, project string) (string, error) { return project + "-1", nil }
	_, folded, err := newSource(st, accessapi.API{Projects: fake}).Transport(ctx, read.Consumer)
	if err != nil || folded == alone || !strings.Contains(folded, "beta-1") || !strings.Contains(folded, "alpha-1") {
		t.Fatalf("revision %q (alone %q): %v", folded, alone, err)
	}
	fake.IncarnationFunc = func(context.Context, string) (string, error) { return "", errShareStore }
	if _, _, err := newSource(st, accessapi.API{Projects: fake}).Transport(ctx, read.Consumer); !errors.Is(err, errShareStore) {
		t.Fatalf("incarnation read: %v", err)
	}
	if _, _, err := newSource(shareFailStore{Store: st, source: true}, accessapi.API{}).Transport(ctx, read.Consumer); !errors.Is(err, errShareStore) {
		t.Fatalf("source identity read: %v", err)
	}
	fake.IncarnationFunc = nil

	// A caller whose credential no longer resolves is refused before the
	// share is read; a share that went away is refused after.
	caller := kernel.WithPrincipal(ctx, read.Subject)
	gone := newSource(st, accessapi.API{
		Projects: fake,
		Authenticator: &accessapitest.Authenticator{CurrentFunc: func(context.Context, kernel.Principal) (kernel.Principal, error) {
			return kernel.Principal{}, errShareStore
		}},
		Authorizer: &accessapitest.Authorizer{},
	})
	q := source.Request{Repo: read.Consumer}
	if _, err := gone.Read(caller, q); !errors.Is(err, source.ErrDenied) {
		t.Fatalf("a caller that no longer resolves: %v", err)
	}
	unshared := newSource(st, accessapi.API{
		Projects:      &accessapitest.Projects{Projects: fake.Projects},
		Authenticator: &accessapitest.Authenticator{},
		Authorizer:    &accessapitest.Authorizer{},
	})
	if _, err := unshared.Read(caller, q); !errors.Is(err, source.ErrDenied) {
		t.Fatalf("an unshared repository: %v", err)
	}
	shared := newSource(st, accessapi.API{
		Projects: fake, Authenticator: &accessapitest.Authenticator{}, Authorizer: &accessapitest.Authorizer{},
	})
	got, err := shared.Read(caller, q)
	if err != nil || got.Network || got.Producer.Key != "alpha-npm" || len(got.Chain) != 1 {
		t.Fatalf("admitted read %+v: %v", got, err)
	}
}
