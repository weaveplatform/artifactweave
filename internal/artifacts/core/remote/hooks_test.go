package remote_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/artifacts/adapters/upstream/fakeupstream"
	artapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/format"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote"
	"github.com/weaveplatform/artifactweave/internal/artifacts/core/remote/source"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// fakeRemoteHooks records the remote Workers the policy runs (HOOK-10):
// wants names the actions a worker wants, decide answers each before
// action for a request.
type fakeRemoteHooks struct {
	mu     sync.Mutex
	wants  map[string]bool
	decide func(action string, req artapi.RemoteRequest) artapi.RemoteDecision
	calls  []string
	after  []http.Header
	reqs   []artapi.RemoteRequest
	// responses are the response headers ALT_ALL_RESPONSES saw.
	responses []http.Header
}

func (f *fakeRemoteHooks) Wants(action, _, _ string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.wants[action]
}

func (f *fakeRemoteHooks) before(action string, req artapi.RemoteRequest) artapi.RemoteDecision {
	f.mu.Lock()
	f.calls = append(f.calls, action)
	f.reqs = append(f.reqs, req)
	decide := f.decide
	f.mu.Unlock()
	if decide == nil {
		return artapi.RemoteDecision{}
	}
	return decide(action, req)
}

func (f *fakeRemoteHooks) BeforeRemoteInfo(_ context.Context, req artapi.RemoteRequest) (artapi.RemoteDecision, error) {
	return f.before(artapi.ActionBeforeRemoteInfo, req), nil
}

func (f *fakeRemoteHooks) BeforeRemoteDownload(_ context.Context, req artapi.RemoteRequest) (artapi.RemoteDecision, error) {
	return f.before(artapi.ActionBeforeRemoteDownload, req), nil
}

func (f *fakeRemoteHooks) AfterRemoteDownload(_ context.Context, req artapi.RemoteRequest, h http.Header) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, artapi.ActionAfterRemoteDownload)
	f.reqs = append(f.reqs, req)
	f.after = append(f.after, h.Clone())
}

func (f *fakeRemoteHooks) AltRemotePath(_ context.Context, req artapi.RemoteRequest) (artapi.RemoteDecision, error) {
	return f.before(artapi.ActionAltRemotePath, req), nil
}

func (f *fakeRemoteHooks) AltAllResponses(
	_ context.Context, req artapi.RemoteRequest, h http.Header,
) (artapi.RemoteDecision, error) {
	f.mu.Lock()
	f.responses = append(f.responses, h.Clone())
	f.mu.Unlock()
	return f.before(artapi.ActionAltAllResponses, req), nil
}

func (f *fakeRemoteHooks) AltResponse(_ context.Context, req artapi.RemoteRequest, _ http.Header) (artapi.RemoteDecision, error) {
	return f.before(artapi.ActionAltResponse, req), nil
}

func (f *fakeRemoteHooks) AltRemoteContent(_ context.Context, req artapi.RemoteRequest) (artapi.RemoteDecision, error) {
	return f.before(artapi.ActionAltRemoteContent, req), nil
}

func (f *fakeRemoteHooks) take() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	calls := f.calls
	f.calls = nil
	return calls
}

func (f *fakeRemoteHooks) set(wants ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.wants = map[string]bool{}
	for _, a := range wants {
		f.wants[a] = true
	}
}

var allRemoteActions = []string{
	artapi.ActionBeforeRemoteInfo, artapi.ActionBeforeRemoteDownload, artapi.ActionAfterRemoteDownload,
}

// hooked is a policy world whose policy runs f.
func hooked(t *testing.T, f *fakeRemoteHooks) *policyWorld {
	t.Helper()
	w := policyFixture(t)
	w.p.Hooks = f
	return w
}

// headers answers each before-action with one header of its own.
func headers(action string, _ artapi.RemoteRequest) artapi.RemoteDecision {
	h := http.Header{}
	if action == artapi.ActionBeforeRemoteInfo {
		h.Set("X-Info", "i1")
	} else {
		h.Set("X-Trace", "w1")
	}
	return artapi.RemoteDecision{Headers: h}
}

// methods lists the upstream's requests as METHOD path.
func methods(up *fakeupstream.Server) []string {
	var out []string
	for _, r := range up.Requests() {
		out = append(out, r.Method+" "+r.Path)
	}
	return out
}

// A cold read runs BEFORE_REMOTE_INFO before the HEAD preflight and
// BEFORE_REMOTE_DOWNLOAD before the GET, each worker's header on its own
// request only, then AFTER_REMOTE_DOWNLOAD once the fill committed, with
// the upstream's response headers. A read the cache answers runs none.
func TestAccRemoteHooksRunAroundTheExchanges(t *testing.T) {
	f := &fakeRemoteHooks{decide: headers}
	f.set(allRemoteActions...)
	w := hooked(t, f)
	w.up.Set("/a.txt", fakeupstream.Resource{Body: []byte("a"), Header: http.Header{"X-Upstream": {"u1"}}})
	q := w.request("a.txt", source.ResourceKindArtifact)
	w.mustRead(q, "a")

	if got := f.take(); !slices.Equal(got, allRemoteActions) {
		t.Fatalf("calls %v", got)
	}
	reqs := w.up.Requests()
	if len(reqs) != 2 || reqs[0].Method != http.MethodHead || reqs[1].Method != http.MethodGet {
		t.Fatalf("exchanges %v", methods(w.up))
	}
	if !reqs[0].HeaderMatches("X-Info", "i1") || reqs[0].HeaderMatches("X-Trace", "w1") {
		t.Fatalf("the HEAD carried %v", reqs[0].Header)
	}
	if !reqs[1].HeaderMatches("X-Trace", "w1") || reqs[1].HeaderMatches("X-Info", "i1") {
		t.Fatalf("the GET carried %v", reqs[1].Header)
	}
	if len(f.after) != 1 || f.after[0].Get("X-Upstream") != "u1" {
		t.Fatalf("after-download headers %v", f.after)
	}
	md := f.reqs[0].Metadata
	if md.RepoPath.Key != w.c.Key || md.RepoPath.Path != "a.txt" || md.Name != "a.txt" ||
		md.RepoType != artapi.GateRepoTypeRemote || f.reqs[0].Principal.Name != "admin" {
		t.Fatalf("request %+v", f.reqs[0])
	}

	w.mustRead(q, "a")
	if got := f.take(); len(got) != 0 {
		t.Fatalf("a cached read ran %v", got)
	}
}

// The alias needs no handling here: the workers module indexes a
// BEFORE_REMOTE_INFO_REQUEST worker under BEFORE_REMOTE_INFO, and a read
// asks for that name only.
func TestUnitRemoteHooksAskTheCanonicalNames(t *testing.T) {
	f := &fakeRemoteHooks{}
	f.set(artapi.ActionBeforeRemoteInfo)
	w := hooked(t, f)
	w.up.Set("/a.txt", fakeupstream.Resource{Body: []byte("a")})
	w.mustRead(w.request("a.txt", source.ResourceKindArtifact), "a")
	if got := f.take(); !slices.Equal(got, []string{artapi.ActionBeforeRemoteInfo}) {
		t.Fatalf("calls %v", got)
	}
}

// An offline repository and an upstream assumed offline run neither
// before-action, and nothing is sent.
func TestAccRemoteHooksSkipOfflineReads(t *testing.T) {
	f := &fakeRemoteHooks{}
	f.set(allRemoteActions...)
	w := hooked(t, f)
	w.up.Set("/a.txt", fakeupstream.Resource{Body: []byte("a")})

	offline := w.request("a.txt", source.ResourceKindArtifact)
	offline.Repo.Offline = ptr(true)
	if _, err := w.read(offline); err == nil {
		t.Fatal("an offline repository fetched")
	}
	state, err := w.db.RemoteCache().State(t.Context(), w.c.Key)
	if err != nil {
		t.Fatal(err)
	}
	state.ConnectionFailures = 10
	state.OfflineUntil = w.clock.Now().Add(time.Hour)
	state.SettingsRevision = "credential-1"
	if err = w.db.RemoteCache().PutState(t.Context(), w.c.Key, state); err != nil {
		t.Fatal(err)
	}
	if _, err := w.read(w.request("a.txt", source.ResourceKindArtifact)); !errors.Is(err, source.ErrAssumedOffline) {
		t.Fatalf("a read while assumed offline: %v", err)
	}
	if got := f.take(); len(got) != 0 || len(w.up.Requests()) != 0 {
		t.Fatalf("calls %v, exchanges %v", got, methods(w.up))
	}
}

// A remote that bypasses HEAD requests sends no info request for a
// download, so only BEFORE_REMOTE_DOWNLOAD runs [I].
func TestAccRemoteHooksBypassHeadRunsTheDownloadOnly(t *testing.T) {
	f := &fakeRemoteHooks{decide: headers}
	f.set(allRemoteActions...)
	w := hooked(t, f)
	w.c.BypassHeadRequests = ptr(true)
	w.up.Set("/a.txt", fakeupstream.Resource{Body: []byte("a")})
	w.mustRead(w.request("a.txt", source.ResourceKindArtifact), "a")
	if got := f.take(); !slices.Equal(got, []string{artapi.ActionBeforeRemoteDownload, artapi.ActionAfterRemoteDownload}) {
		t.Fatalf("calls %v", got)
	}
	if got := methods(w.up); !slices.Equal(got, []string{"GET /a.txt"}) {
		t.Fatalf("exchanges %v", got)
	}
}

// refusal checks that err is a worker's 403 with message.
func refusal(t *testing.T, err error, message string) {
	t.Helper()
	var rejected *format.RejectionError
	if !errors.As(err, &rejected) || rejected.Status != http.StatusForbidden || rejected.Message != message {
		t.Fatalf("refusal: %v", err)
	}
}

// noTrace checks that a refused read left no cache entry, no negative
// entry and no failure state.
func noTrace(t *testing.T, w *policyWorld, q source.Request) {
	t.Helper()
	e, err := w.db.RemoteCache().Read(t.Context(), w.p.CacheKey(q, "credential-1"))
	if !errors.Is(err, kernel.ErrNotFound) || !e.NegativeUntil.IsZero() {
		t.Fatalf("entry %+v %v", e, err)
	}
	state, err := w.db.RemoteCache().State(t.Context(), w.c.Key)
	if err != nil {
		t.Fatal(err)
	}
	if state.ConnectionFailures != 0 || !state.OfflineUntil.IsZero() || !state.RetryAfterUntil.IsZero() {
		t.Fatalf("failure state %+v", state)
	}
}

// A STOP from BEFORE_REMOTE_INFO answers 403 with its message and sends the
// upstream nothing; one from BEFORE_REMOTE_DOWNLOAD sends the HEAD and no
// GET. Neither leaves a cache entry, a negative entry or a failure state,
// and the next read without the worker fills as usual.
func TestAccRemoteHooksStopRefusesWithoutATrace(t *testing.T) {
	for _, action := range []string{artapi.ActionBeforeRemoteInfo, artapi.ActionBeforeRemoteDownload} {
		t.Run(action, func(t *testing.T) {
			f := &fakeRemoteHooks{decide: func(a string, _ artapi.RemoteRequest) artapi.RemoteDecision {
				if a == action {
					return artapi.RemoteDecision{Outcome: artapi.GateRefuse, Message: "blocked by w", Worker: "w"}
				}
				return artapi.RemoteDecision{}
			}}
			f.set(allRemoteActions...)
			w := hooked(t, f)
			w.up.Set("/blocked.tgz", fakeupstream.Resource{Body: []byte("b")})
			q := w.request("blocked.tgz", source.ResourceKindArtifact)
			_, err := w.read(q)
			refusal(t, err, "blocked by w")
			want := []string(nil)
			if action == artapi.ActionBeforeRemoteDownload {
				want = []string{"HEAD /blocked.tgz"}
			}
			if got := methods(w.up); !slices.Equal(got, want) {
				t.Fatalf("exchanges %v, want %v", got, want)
			}
			if got := f.take(); slices.Contains(got, artapi.ActionAfterRemoteDownload) {
				t.Fatalf("a refused read ran %v", got)
			}
			noTrace(t, w, q)

			f.set()
			w.mustRead(q, "b")
		})
	}
}

// A refusal without a message names the file and the worker [I], and a
// refused read is never answered from an expired copy [I].
func TestAccRemoteHooksStopServesNoStaleCopy(t *testing.T) {
	f := &fakeRemoteHooks{}
	w := hooked(t, f)
	w.up.Set("/a.txt", fakeupstream.Resource{Body: []byte("a"), Header: http.Header{"Cache-Control": {"max-age=1"}}})
	q := w.request("a.txt", source.ResourceKindArtifact)
	q.Resource.Mutable = true
	w.mustRead(q, "a")
	w.clock.Advance(time.Hour)
	f.decide = func(string, artapi.RemoteRequest) artapi.RemoteDecision {
		return artapi.RemoteDecision{Outcome: artapi.GateRefuse, Worker: "guard"}
	}
	f.set(artapi.ActionBeforeRemoteInfo)
	_, err := w.read(q)
	refusal(t, err, "Download of 'remote/a.txt' was refused by worker 'guard'")
}

// A worker cannot set the repository's credentials, the host or the
// policy's validators; its other headers go out after the credential
// preparation. A WARN proceeds and adds its message to the request's
// warning carrier.
func TestAccRemoteHooksFilterHeadersAndWarn(t *testing.T) {
	f := &fakeRemoteHooks{decide: func(string, artapi.RemoteRequest) artapi.RemoteDecision {
		return artapi.RemoteDecision{Outcome: artapi.GateWarn, Message: "careful", Headers: http.Header{
			"Authorization": {"Bearer stolen"}, "Host": {"evil.example"}, "If-None-Match": {`"x"`},
			"X-Kept": {"k"},
		}}
	}}
	f.set(artapi.ActionBeforeRemoteDownload)
	w := hooked(t, f)
	w.up.Set("/a.txt", fakeupstream.Resource{Body: []byte("a")})
	ctx := artapi.WithGateWarnings(t.Context())
	if _, err := w.p.Read(ctx, w.request("a.txt", source.ResourceKindArtifact), w.permit); err != nil {
		t.Fatal(err)
	}
	get := w.up.Requests()[1]
	if get.HeaderMatches("Authorization", "Bearer stolen") || get.HeaderMatches("If-None-Match", `"x"`) ||
		get.Host == "evil.example" || !get.HeaderMatches("X-Kept", "k") {
		t.Fatalf("the GET carried %v to %s", get.Header, get.Host)
	}
	if got := artapi.GateWarnings(ctx); !slices.Equal(got, []string{"careful"}) {
		t.Fatalf("warnings %v", got)
	}
}

// Two concurrent cold reads that a worker wants never share a flight:
// each makes its own exchange with its own worker's headers, so a flight
// never mixes header sets [I]. Reads no worker wants keep sharing one
// (TestAccPolicyConcurrentMissCancellationAndIsolation).
func TestAccRemoteHooksReadsWithWorkersTakeTheirOwnExchange(t *testing.T) {
	both := make(chan struct{})
	var once sync.Once
	var arrived sync.WaitGroup
	arrived.Add(2)
	f := &fakeRemoteHooks{decide: func(action string, req artapi.RemoteRequest) artapi.RemoteDecision {
		if action == artapi.ActionBeforeRemoteDownload {
			// Both reads are past their HEAD before either GET goes out.
			arrived.Done()
			go once.Do(func() { arrived.Wait(); close(both) })
			<-both
		}
		return artapi.RemoteDecision{Headers: http.Header{"X-Reader": {req.Principal.Name}}}
	}}
	f.set(artapi.ActionBeforeRemoteDownload)
	w := hooked(t, f)
	w.up.Set("/a.txt", fakeupstream.Resource{Body: []byte("a")})
	errs := make(chan error, 2)
	for _, name := range []string{"alice", "bob"} {
		q := w.request("a.txt", source.ResourceKindArtifact)
		q.Subject.Name = name
		go func() { _, err := w.read(q); errs <- err }()
	}
	for range 2 {
		// Two fills of one path race to publish; the one whose cache
		// token the other's publication moved on serves that copy.
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	gets := 0
	readers := map[string]bool{}
	for _, r := range w.up.Requests() {
		if r.Method != http.MethodGet {
			continue
		}
		gets++
		for _, name := range []string{"alice", "bob"} {
			if r.HeaderMatches("X-Reader", name) {
				readers[name] = true
			}
		}
	}
	if gets != 2 || len(readers) != 2 {
		t.Fatalf("GETs %d, readers %v", gets, readers)
	}
}

// A no-store read, a miss and a revalidated copy commit no fill, so none
// runs AFTER_REMOTE_DOWNLOAD.
func TestAccRemoteHooksAfterDownloadOnlyForACommittedFill(t *testing.T) {
	f := &fakeRemoteHooks{}
	f.set(artapi.ActionAfterRemoteDownload)
	w := hooked(t, f)
	w.up.Set("/a.txt", fakeupstream.Resource{Body: []byte("a"), ETag: `"e1"`})
	noStore := w.request("a.txt", source.ResourceKindArtifact)
	noStore.Repo.StoreArtifactsLocally = ptr(false)
	w.mustRead(noStore, "a")
	if _, err := w.read(w.request("missing.txt", source.ResourceKindArtifact)); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatal(err)
	}
	if got := f.take(); len(got) != 0 {
		t.Fatalf("calls %v", got)
	}
	mutable := w.request("a.txt", source.ResourceKindArtifact)
	mutable.Resource.Mutable = true
	w.mustRead(mutable, "a")
	w.clock.Advance(time.Hour)
	w.mustRead(mutable, "a")
	if got := f.take(); !slices.Equal(got, []string{artapi.ActionAfterRemoteDownload}) {
		t.Fatalf("calls %v", got)
	}
}

// With hooks registered but no worker that wants the read, the policy
// asks two map lookups and allocates nothing for them.
func TestUnitRemoteHooksUnwantedAllocateNothing(t *testing.T) {
	f := &fakeRemoteHooks{}
	f.set()
	p := &remote.Policy{Hooks: f}
	q := source.Request{}
	if allocs := testing.AllocsPerRun(100, func() { _ = remote.HooksFor(p, q) }); allocs != 0 {
		t.Fatalf("%v allocations", allocs)
	}
}
