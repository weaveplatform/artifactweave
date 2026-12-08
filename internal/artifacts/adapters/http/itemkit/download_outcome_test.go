package itemkit_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/api/accessapitest"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	artifactshttp "github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/itemkit"
	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/http/itemkit/kittest"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
)

// fakeAfter is an artapi.AfterHook whose workers want what wants says; it
// records every After.
type fakeAfter struct {
	wants func(action, repoKey, path string) bool
	mu    sync.Mutex
	calls []artapi.AfterRequest
}

func (f *fakeAfter) Wants(action, repoKey, path string) bool { return f.wants(action, repoKey, path) }

func (f *fakeAfter) After(_ context.Context, req artapi.AfterRequest) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, req)
}

// take returns the calls since the last take.
func (f *fakeAfter) take() []artapi.AfterRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.calls
	f.calls = nil
	return out
}

func wantsAll(string, string, string) bool { return true }

// failingBlobs signs every URL, and fails every Open while broken is set.
type failingBlobs struct {
	blob.Store
	mu     sync.Mutex
	broken bool
}

func (b *failingBlobs) Open(ctx context.Context, sha256 string) (io.ReadSeekCloser, blob.Info, error) {
	b.mu.Lock()
	broken := b.broken
	b.mu.Unlock()
	if broken {
		return nil, blob.Info{}, errors.New("blob gone")
	}
	return b.Store.Open(ctx, sha256) //nolint:wrapcheck // a pass-through store
}

func (b *failingBlobs) Signs(blob.Via) bool { return true }

func (b *failingBlobs) SignURL(context.Context, string, blob.SignOptions) (string, error) {
	return "https://cdn.example/signed", nil
}

func (b *failingBlobs) breaks(v bool) {
	b.mu.Lock()
	b.broken = v
	b.mu.Unlock()
}

// afterWorld is a kittest world whose item routes run behind
// TrackDownloads with hook and gate.
type afterWorld struct {
	world *kittest.World[*inmem.Store]
	blobs *failingBlobs
	h     http.Handler
}

func newAfterWorld(t *testing.T, hook artapi.AfterHook, gate artapi.Gate) *afterWorld {
	t.Helper()
	w := kittest.New(t, inmem.New())
	blobs := &failingBlobs{Store: w.Blobs}
	api := artifactshttp.New(artifactshttp.Deps{
		Store: w.Store,
		Deps: itemkit.Deps{
			Blobs: blobs, Gate: gate, After: hook,
			Access: accessapi.API{Authorizer: &accessapitest.Authorizer{}},
			Logger: slog.New(slog.DiscardHandler),
		},
	})
	router := chi.NewRouter()
	router.Use(api.Kit.TrackDownloads)
	api.RegisterItemRoutes(router)
	return &afterWorld{world: w, blobs: blobs, h: router}
}

func (a *afterWorld) do(r *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	a.h.ServeHTTP(rec, r)
	return rec
}

// one is the single call of calls, which must be action's.
func one(t *testing.T, label string, calls []artapi.AfterRequest, action string) artapi.AfterDownloadPayload {
	t.Helper()
	if len(calls) != 1 || calls[0].Action != action {
		t.Fatalf("%s: staged %+v, want one %s", label, calls, action)
	}
	p, ok := calls[0].Payload.(artapi.AfterDownloadPayload)
	if !ok || p.Metadata == nil {
		t.Fatalf("%s: payload %+v", label, calls[0].Payload)
	}
	return p
}

// TestUnitAfterDownloadStatuses classifies a download's answer: 200, a 206
// from the first byte, a HEAD and a checksum stage AFTER_DOWNLOAD once,
// with the request's headers; a 304, a 416 and a later range stage
// nothing; a 404 for a readable file and a missing blob (500) stage
// AFTER_DOWNLOAD_ERROR with requestHeaders.
func TestUnitAfterDownloadStatuses(t *testing.T) {
	hook := &fakeAfter{wants: wantsAll}
	a := newAfterWorld(t, hook, nil)
	it := a.world.Put(t, a.world.Local, false, "a.txt", []byte("abcdef"))

	r := kittest.Request(t, http.MethodGet, "/artifactory/libs-local/a.txt")
	r.Header.Set("X-Trace", "t1")
	r.Header.Set("Authorization", "Bearer secret")
	rec := a.do(r)
	if rec.Code != http.StatusOK || rec.Body.String() != "abcdef" {
		t.Fatalf("GET: %d %s", rec.Code, rec.Body)
	}
	calls := hook.take()
	p := one(t, "GET", calls, artapi.ActionAfterDownload)
	if calls[0].RepoKey != kittest.LocalKey || calls[0].Path != "a.txt" || calls[0].Class != repo.Local ||
		calls[0].Principal.Name != kittest.Admin.Name {
		t.Fatalf("GET request %+v", calls[0])
	}
	if p.Headers["X-Trace"].Value[0] != "t1" || p.RequestHeaders != nil || p.Metadata.HeadOnly ||
		p.Metadata.Checksum || p.Metadata.RepoPath.ID != kittest.LocalKey+":a.txt" || p.UserContext.ID != kittest.Admin.Name {
		t.Fatalf("GET payload %+v %+v", p, p.Metadata)
	}
	if _, ok := p.Headers["Authorization"]; ok {
		t.Fatal("the payload carries the credentials")
	}

	head := a.do(kittest.Request(t, http.MethodHead, "/artifactory/libs-local/a.txt"))
	if p := one(t, "HEAD", hook.take(), artapi.ActionAfterDownload); head.Code != http.StatusOK || !p.Metadata.HeadOnly {
		t.Fatalf("HEAD: %d %+v", head.Code, p.Metadata)
	}

	for _, tc := range []struct {
		rng    string
		status int
		staged bool
	}{
		{"bytes=0-1", http.StatusPartialContent, true},
		{"bytes=2-3", http.StatusPartialContent, false},
		{"bytes=100-", http.StatusRequestedRangeNotSatisfiable, false},
	} {
		r := kittest.Request(t, http.MethodGet, "/artifactory/libs-local/a.txt")
		r.Header.Set("Range", tc.rng)
		if rec := a.do(r); rec.Code != tc.status {
			t.Fatalf("%s: %d", tc.rng, rec.Code)
		}
		calls := hook.take()
		if tc.staged {
			one(t, tc.rng, calls, artapi.ActionAfterDownload)
		} else if len(calls) != 0 {
			t.Fatalf("%s staged %+v", tc.rng, calls)
		}
	}

	r = kittest.Request(t, http.MethodGet, "/artifactory/libs-local/a.txt")
	r.Header.Set("If-None-Match", `"`+it.Actual.SHA1+`"`)
	if rec := a.do(r); rec.Code != http.StatusNotModified || len(hook.take()) != 0 {
		t.Fatalf("304: %d", rec.Code)
	}

	sum := a.do(kittest.Request(t, http.MethodGet, "/artifactory/libs-local/a.txt.sha1"))
	p = one(t, "checksum", hook.take(), artapi.ActionAfterDownload)
	if sum.Code != http.StatusOK || !p.Metadata.Checksum || p.Metadata.RepoPath.Path != "a.txt.sha1" {
		t.Fatalf("checksum: %d %+v", sum.Code, p.Metadata)
	}

	miss := a.do(kittest.Request(t, http.MethodGet, "/artifactory/libs-local/missing.txt"))
	p = one(t, "404", hook.take(), artapi.ActionAfterDownloadError)
	if miss.Code != http.StatusNotFound || p.RequestHeaders == nil || p.Headers != nil ||
		p.Metadata.RepoPath.Path != "missing.txt" {
		t.Fatalf("404: %d %+v", miss.Code, p)
	}

	a.blobs.breaks(true)
	broken := a.do(kittest.Request(t, http.MethodGet, "/artifactory/libs-local/a.txt"))
	a.blobs.breaks(false)
	if p := one(t, "500", hook.take(), artapi.ActionAfterDownloadError); broken.Code != http.StatusInternalServerError ||
		p.Metadata.RepoPath.Path != "a.txt" {
		t.Fatalf("500: %d %+v", broken.Code, p.Metadata)
	}
}

// brokenPipe is a client that goes away after the status line: every
// body write fails.
type brokenPipe struct{ *httptest.ResponseRecorder }

func (b brokenPipe) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

// TestUnitAfterDownloadInterrupted: a stream that started 200 and did not
// complete stages AFTER_DOWNLOAD, as the download was initiated, and then
// AFTER_DOWNLOAD_ERROR once.
func TestUnitAfterDownloadInterrupted(t *testing.T) {
	hook := &fakeAfter{wants: wantsAll}
	a := newAfterWorld(t, hook, nil)
	a.world.Put(t, a.world.Local, false, "a.txt", []byte("abcdef"))
	rec := httptest.NewRecorder()
	a.h.ServeHTTP(brokenPipe{rec}, kittest.Request(t, http.MethodGet, "/artifactory/libs-local/a.txt"))
	calls := hook.take()
	if len(calls) != 2 || calls[0].Action != artapi.ActionAfterDownload ||
		calls[1].Action != artapi.ActionAfterDownloadError {
		t.Fatalf("staged %+v", calls)
	}
	if calls[1].Payload.(artapi.AfterDownloadPayload).RequestHeaders == nil {
		t.Fatal("the error carries no requestHeaders")
	}
}

// TestUnitAfterDownloadRedirect: a download answered by a redirect to a
// signed URL stages AFTER_DOWNLOAD at the redirect.
func TestUnitAfterDownloadRedirect(t *testing.T) {
	hook := &fakeAfter{wants: wantsAll}
	a := newAfterWorld(t, hook, nil)
	redirecting := repo.Config{Key: "redirect-local", Class: repo.Local, DownloadRedirect: repo.Flex(true)}
	if err := a.world.Store.Repos().Create(t.Context(), *repo.Defaults(&redirecting)); err != nil {
		t.Fatal(err)
	}
	a.world.Put(t, redirecting, false, "big.bin", []byte("content"))
	rec := a.do(kittest.Request(t, http.MethodGet, "/artifactory/redirect-local/big.bin"))
	if rec.Code < 300 || rec.Code > 399 {
		t.Fatalf("no redirect: %d %s", rec.Code, rec.Body)
	}
	one(t, "redirect", hook.take(), artapi.ActionAfterDownload)
}

// TestUnitAfterDownloadVirtual: through a virtual repository repoPath is
// the member's and originalRepoPath the virtual path; the filter is the
// member's.
func TestUnitAfterDownloadVirtual(t *testing.T) {
	hook := &fakeAfter{wants: wantsAll}
	a := newAfterWorld(t, hook, nil)
	a.world.Put(t, a.world.Local, false, "v/a.txt", []byte("a"))
	if rec := a.do(kittest.Request(t, http.MethodGet, "/artifactory/libs/v/a.txt")); rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	calls := hook.take()
	m := one(t, "virtual", calls, artapi.ActionAfterDownload).Metadata
	if calls[0].RepoKey != kittest.LocalKey || m.RepoPath.Key != kittest.LocalKey ||
		m.OriginalRepoPath.Key != kittest.VirtualKey || m.OriginalRepoPath.Path != "v/a.txt" {
		t.Fatalf("virtual: %+v %+v", calls[0], m)
	}
}

// TestUnitAfterDownloadRefusals: a caller refused by authorization (403,
// or 401 anonymously) and a before-action's STOP stage nothing, so a
// worker learns nothing about a path the caller may not read.
func TestUnitAfterDownloadRefusals(t *testing.T) {
	hook := &fakeAfter{wants: wantsAll}
	gate := &fakeGate{
		wants: downloadsOnly,
		decide: func(req artapi.GateRequest) artapi.GateDecision {
			if req.Path == "stop.txt" {
				return artapi.GateDecision{Outcome: artapi.GateRefuse, Message: "no", Worker: "guard"}
			}
			return artapi.GateDecision{}
		},
	}
	a := newAfterWorld(t, hook, gate)
	a.world.Put(t, a.world.Local, false, "stop.txt", []byte("s"))
	a.world.Put(t, a.world.Local, false, "a.txt", []byte("a"))
	if rec := a.do(kittest.Request(t, http.MethodGet, "/artifactory/libs-local/stop.txt")); rec.Code != http.StatusForbidden {
		t.Fatalf("STOP: %d", rec.Code)
	}
	if calls := hook.take(); len(calls) != 0 {
		t.Fatalf("STOP staged %+v", calls)
	}
	for _, p := range []kernel.Principal{{Name: "bob"}, {Name: kernel.AnonymousUser, Anonymous: true}} {
		for _, path := range []string{"a.txt", "missing.txt"} {
			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/artifactory/libs-local/"+path, nil)
			r = r.WithContext(accessapi.WithCaller(r.Context(), p, &accessapitest.Decider{}))
			rec := a.do(r)
			if rec.Code == http.StatusOK {
				t.Fatalf("%s read %s", p.Name, path)
			}
			if calls := hook.take(); len(calls) != 0 {
				t.Fatalf("%s on %s (%d) staged %+v", p.Name, path, rec.Code, calls)
			}
		}
	}
}

// TestUnitAfterDownloadWantsEachAction: a hook that wants only the error
// action stages nothing for a success, and nothing at all for a file its
// workers' filter does not select.
func TestUnitAfterDownloadWantsEachAction(t *testing.T) {
	hook := &fakeAfter{wants: func(action, key, p string) bool {
		return action == artapi.ActionAfterDownloadError && (key == "" || p != "other.txt")
	}}
	a := newAfterWorld(t, hook, nil)
	a.world.Put(t, a.world.Local, false, "a.txt", []byte("a"))
	a.do(kittest.Request(t, http.MethodGet, "/artifactory/libs-local/a.txt"))
	a.do(kittest.Request(t, http.MethodGet, "/artifactory/libs-local/other.txt"))
	if calls := hook.take(); len(calls) != 0 {
		t.Fatalf("staged %+v", calls)
	}
	a.do(kittest.Request(t, http.MethodGet, "/artifactory/libs-local/gone.txt"))
	one(t, "gone", hook.take(), artapi.ActionAfterDownloadError)
}

// TestUnitTrackDownloadsWithoutWorkers: with no enabled worker of either
// action, TrackDownloads hands the request on as it came, allocating
// nothing, and the hook stages nothing; without a hook it is not a
// middleware at all.
func TestUnitTrackDownloadsWithoutWorkers(t *testing.T) {
	hook := &fakeAfter{wants: func(string, string, string) bool { return false }}
	var seenW http.ResponseWriter
	var seenR *http.Request
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { seenW, seenR = w, r })
	h := (&itemkit.Kit{Deps: itemkit.Deps{After: hook}}).TrackDownloads(next)
	w := httptest.NewRecorder()
	r := kittest.Request(t, http.MethodGet, "/artifactory/libs-local/a.txt")
	if allocs := testing.AllocsPerRun(100, func() { h.ServeHTTP(w, r) }); allocs != 0 {
		t.Fatalf("%v allocations per download without workers", allocs)
	}
	if seenW != w || seenR != r {
		t.Fatal("the request was wrapped without workers")
	}
	bare := (&itemkit.Kit{}).TrackDownloads(next)
	bare.ServeHTTP(w, r)
	if seenW != w {
		t.Fatal("a kit without a hook wrapped the request")
	}

	a := newAfterWorld(t, hook, nil)
	a.world.Put(t, a.world.Local, false, "a.txt", []byte("a"))
	a.do(kittest.Request(t, http.MethodGet, "/artifactory/libs-local/a.txt"))
	a.do(kittest.Request(t, http.MethodGet, "/artifactory/libs-local/gone.txt"))
	if calls := hook.take(); len(calls) != 0 {
		t.Fatalf("staged %+v", calls)
	}
}

// BenchmarkUnitTrackDownloadsWithoutWorkers measures what TrackDownloads
// adds to a download with no after-download worker: the hook's two
// lookups, with no allocation.
func BenchmarkUnitTrackDownloadsWithoutWorkers(b *testing.B) {
	hook := &fakeAfter{wants: func(string, string, string) bool { return false }}
	h := (&itemkit.Kit{Deps: itemkit.Deps{After: hook}}).TrackDownloads(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	w := httptest.NewRecorder()
	r := kittest.Request(b, http.MethodGet, "/artifactory/libs-local/a.txt")
	b.ReportAllocs()
	for b.Loop() {
		h.ServeHTTP(w, r)
	}
}
