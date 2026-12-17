package artifacts

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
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
	m := &Module{}
	tr := projectTransport{m: m}
	ctx := source.WithProjectRead(context.Background(), admittedRead())
	if _, err := tr.RoundTrip(sourceRequest(t, ctx, http.MethodGet, "/artifactory/api/npm/alpha-npm/pkg")); !errors.Is(err, source.ErrUnavailable) {
		t.Fatalf("no router bound: %v", err)
	}
	m.SetProjectSourceHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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

func TestUnitProjectTransportEndsWithItsHandler(t *testing.T) {
	m := &Module{}
	tr := projectTransport{m: m}
	ctx := source.WithProjectRead(context.Background(), admittedRead())

	// A handler that panics ends the body with an error.
	m.SetProjectSourceHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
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
	m.SetProjectSourceHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	m.SetProjectSourceHandler(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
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
	m := &Module{store: st, access: accessapi.API{Projects: projects}}
	read := admittedRead()
	if _, _, err := m.currentShare(ctx, read.Consumer); err != nil {
		t.Fatalf("connected: %v", err)
	}
	for name, c := range map[string]repo.Config{
		"no project":         {Key: "x", Class: repo.Remote, UpstreamRepoKey: "alpha-npm"},
		"not shared":         {Key: "x", Class: repo.Remote, ProjectKey: "gamma", UpstreamRepoKey: "alpha-npm"},
		"shared directly":    {Key: "x", Class: repo.Remote, ProjectKey: "beta", PackageType: repo.Maven, UpstreamRepoKey: "alpha-maven"},
		"source gone":        {Key: "x", Class: repo.Remote, ProjectKey: "beta", UpstreamRepoKey: "absent"},
		"other package type": {Key: "x", Class: repo.Remote, ProjectKey: "beta", PackageType: repo.Maven, UpstreamRepoKey: "alpha-npm"},
	} {
		if _, _, err := m.currentShare(ctx, c); !errors.Is(err, source.ErrDenied) {
			t.Errorf("%s: %v", name, err)
		}
	}
	permit := source.Permit{}
	q := source.Request{Repo: read.Consumer}
	if err := m.checkProjectShare(ctx, q, permit); err != nil {
		t.Fatalf("current share: %v", err)
	}
	if err := m.checkProjectShare(ctx, source.Request{Repo: repo.Config{Key: "plain", Class: repo.Remote}}, permit); err != nil {
		t.Fatalf("an ordinary remote: %v", err)
	}

	// The incoming read's own checks.
	in := source.WithIncomingRead(ctx, read)
	d := &accessapitest.Decider{Admin: true}
	if got, err := m.narrowIncoming(ctx, read.Subject, d); err != nil || got != accessapi.Decider(d) {
		t.Fatalf("outside an in-process read: %v %v", got, err)
	}
	if got, err := m.narrowIncoming(in, read.Subject, d); err != nil || got.IsAdmin() {
		t.Fatalf("narrowed: %v %v", got, err)
	}
	if _, err := m.narrowIncoming(in, kernel.Principal{Name: "eve"}, d); !errors.Is(err, source.ErrDenied) {
		t.Fatalf("another caller: %v", err)
	}
	projects.Revisions["alpha-npm"] = "r2"
	if _, err := m.narrowIncoming(in, read.Subject, d); !errors.Is(err, source.ErrSuperseded) {
		t.Fatalf("a share made again: %v", err)
	}
	delete(projects.Shares, "alpha-npm")
	if _, err := m.narrowIncoming(in, read.Subject, d); !errors.Is(err, source.ErrDenied) {
		t.Fatalf("an unshared read: %v", err)
	}

	// No caller, or a read that returns to a remote it came through.
	if _, err := m.projectRead(ctx, q); !errors.Is(err, source.ErrDenied) {
		t.Fatalf("no caller: %v", err)
	}
	loop := read
	loop.Chain = []string{"beta-npm"}
	looped := kernel.WithPrincipal(source.WithIncomingRead(ctx, loop), read.Subject)
	if _, err := m.projectRead(looped, q); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("a loop: %v", err)
	}

	// The revision folds the incarnations of the shared repository and the
	// projects; a shared repository that is gone has none.
	if _, _, err := m.projectSource(ctx, repo.Config{UpstreamRepoKey: "absent"}); err == nil {
		t.Fatal("a missing shared repository has a revision")
	}
}
