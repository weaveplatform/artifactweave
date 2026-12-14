package runctx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/revocation"
	workersapi "github.com/weaveplatform/artifactweave/internal/workers/api"
	"github.com/weaveplatform/artifactweave/internal/workers/core/definitions"
	"github.com/weaveplatform/artifactweave/internal/workers/core/model"
	"github.com/weaveplatform/artifactweave/internal/workers/core/port"
)

// fakeTokens records the tokens it issues and revokes.
type fakeTokens struct {
	accessapi.Tokens
	mu      sync.Mutex
	issued  []accessapi.TokenRequest
	revoked []string
	err     error
}

func (f *fakeTokens) Issue(_ context.Context, r accessapi.TokenRequest) (accessapi.IssuedToken, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return accessapi.IssuedToken{}, f.err
	}
	f.issued = append(f.issued, r)
	n := len(f.issued)
	return accessapi.IssuedToken{AccessToken: "token-" + string(rune('0'+n)), TokenID: "id-" + string(rune('0'+n))}, nil
}

func (f *fakeTokens) RevokeID(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.revoked = append(f.revoked, id)
	return nil
}

func (f *fakeTokens) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.issued)
}

// fakeIdentity knows the users in users, by status.
type fakeIdentity struct {
	accessapi.Identity
	users map[string]string
}

func (f fakeIdentity) User(_ context.Context, name string) (accessapi.UserInfo, error) {
	status, ok := f.users[name]
	if !ok {
		return accessapi.UserInfo{}, kernel.ErrNotFound
	}
	return accessapi.UserInfo{Name: name, Status: status}, nil
}

// fakeStore holds saved secrets by worker.
type fakeStore struct {
	port.WorkerStore
	secrets map[string]map[string]string
	err     error
	// chains holds the Chains' shared secrets by chain.
	chains   map[string]map[string]string
	chainErr error
}

func (f fakeStore) Workers() port.WorkerStore { return f }

func (f fakeStore) ChainSecrets(_ context.Context, chain string) (map[string]string, error) {
	if f.chainErr != nil {
		return nil, f.chainErr
	}
	s, ok := f.chains[chain]
	if !ok {
		return nil, kernel.ErrNotFound
	}
	return s, nil
}

func (f fakeStore) Secrets(_ context.Context, worker string) (map[string]string, error) {
	if f.err != nil {
		return nil, f.err
	}
	s, ok := f.secrets[worker]
	if !ok {
		return nil, kernel.ErrNotFound
	}
	return s, nil
}

// fixture is a Runtime over the fakes, with a creator "maker" and a
// disabled user "gone".
type fixture struct {
	r      *Runtime
	tokens *fakeTokens
	logs   *syncWriter
}

func newFixture(t *testing.T, mutate func(*Deps)) fixture {
	t.Helper()
	tokens := &fakeTokens{}
	logs := &syncWriter{w: &bytes.Buffer{}}
	d := Deps{
		Revocation: revocation.Off(),
		Tokens:     tokens,
		Identity:   fakeIdentity{users: map[string]string{"maker": "enabled", "caller": "", "gone": "disabled"}},
		Store:      fakeStore{secrets: map[string]map[string]string{"w": {"k": "saved-MARKER-secret", "other": "x"}}},
		BaseURL:    "https://reg.example:8443",
		Log:        slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}
	if mutate != nil {
		mutate(&d)
	}
	r, err := New(d)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Close)
	return fixture{r: r, tokens: tokens, logs: logs}
}

// syncWriter is a log buffer the fire-and-forget goroutines write while the
// test reads it.
type syncWriter struct {
	mu sync.Mutex
	w  *bytes.Buffer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p) //nolint:wrapcheck // a test buffer
}

func (s *syncWriter) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.String()
}

func worker() model.Worker {
	return model.Worker{Key: "w", Action: "AFTER_CREATE", CreatedBy: "maker"}
}

// call sends one Call with args as a JSON array.
func call(t *testing.T, s *Services, service, method string, args ...any) (json.RawMessage, error) {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return s.Call(t.Context(), service, method, raw)
}

func mustCall(t *testing.T, s *Services, service, method string, args ...any) json.RawMessage {
	t.Helper()
	v, err := call(t, s, service, method, args...)
	if err != nil {
		t.Fatalf("%s.%s: %v", service, method, err)
	}
	return v
}

func refusedWith(t *testing.T, err error, msg string) {
	t.Helper()
	if err == nil || err.Error() != msg {
		t.Fatalf("error = %v, want %q", err, msg)
	}
}

func TestUnitPlatformTokenLazyAndRevoked(t *testing.T) {
	f := newFixture(t, nil)
	deadline := time.Now().Add(20 * time.Second)
	// No token is asked for: none is issued and Close revokes nothing.
	s := f.r.Services(Execution{Worker: worker(), Deadline: deadline})
	if err := s.Close(t.Context()); err != nil || f.tokens.count() != 0 || len(f.tokens.revoked) != 0 {
		t.Fatalf("an unused execution: close %v, %d issued, %v revoked", err, f.tokens.count(), f.tokens.revoked)
	}

	s = f.r.Services(Execution{Worker: worker(), Deadline: deadline})
	first := mustCall(t, s, ServiceToken, "get")
	second := mustCall(t, s, ServiceToken, "get")
	if string(first) != `"token-1"` || string(second) != string(first) || f.tokens.count() != 1 {
		t.Fatalf("token reads %s and %s, %d issued; want one token", first, second, f.tokens.count())
	}
	r := f.tokens.issued[0]
	if r.Username != "maker" || r.Scope.String() != kernel.UserScope().String() || !r.ForceRevocable || r.Refreshable ||
		r.Description != "worker:w:AFTER_CREATE" || !r.NotAfter.Equal(deadline.Add(time.Minute)) ||
		r.ExpiresIn == nil || *r.ExpiresIn <= 0 || *r.ExpiresIn > 81*time.Second {
		t.Fatalf("token request = %+v", r)
	}
	if err := s.Close(t.Context()); err != nil || len(f.tokens.revoked) != 1 || f.tokens.revoked[0] != "id-1" {
		t.Fatalf("close: %v, revoked %v", err, f.tokens.revoked)
	}
	// A second Close revokes nothing more.
	if err := s.Close(t.Context()); err != nil || len(f.tokens.revoked) != 1 {
		t.Fatalf("second close: %v, revoked %v", err, f.tokens.revoked)
	}

	// Unsaved code runs as the caller.
	s = f.r.Services(Execution{Worker: model.Worker{Action: "GENERIC_EVENT"}, Caller: "caller", Test: true, Deadline: deadline})
	mustCall(t, s, ServiceToken, "get")
	if got := f.tokens.issued[len(f.tokens.issued)-1]; got.Username != "caller" || got.Description != "worker::GENERIC_EVENT" {
		t.Fatalf("unsaved code's token request = %+v", got)
	}

	// A creator who is gone, disabled or refused a token has none, and
	// platformHttp rejects with the same text.
	for name, e := range map[string]Execution{
		"missing":  {Worker: model.Worker{Key: "w", CreatedBy: "nobody"}},
		"disabled": {Worker: model.Worker{Key: "w", CreatedBy: "gone"}},
		"no user":  {Worker: model.Worker{Key: "w"}},
	} {
		s := f.r.Services(e)
		_, err := call(t, s, ServiceToken, "get")
		refusedWith(t, err, MsgTokenUnavailable)
		f.r.SetPlatformHandler(http.NotFoundHandler())
		_, err = call(t, s, ServicePlatform, "request", "GET", "/x")
		refusedWith(t, err, MsgTokenUnavailable)
		_ = name
	}
	f.tokens.err = errors.New("token: restricted issuance")
	_, err := call(t, f.r.Services(Execution{Worker: worker()}), ServiceToken, "get")
	refusedWith(t, err, MsgTokenUnavailable)
	// Without the token service or the identity reader, no token.
	for _, mutate := range []func(*Deps){func(d *Deps) { d.Tokens = nil }, func(d *Deps) { d.Identity = nil }} {
		g := newFixture(t, mutate)
		_, err := call(t, g.r.Services(Execution{Worker: worker()}), ServiceToken, "get")
		refusedWith(t, err, MsgTokenUnavailable)
	}
}

// platformRecorder is a handler standing in for the router.
type platformRecorder struct {
	mu   sync.Mutex
	reqs []*http.Request
	body []string
	// reply writes the response; nil answers 200 with a JSON echo.
	reply func(w http.ResponseWriter, r *http.Request)
}

func (p *platformRecorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	p.mu.Lock()
	p.reqs = append(p.reqs, r)
	p.body = append(p.body, string(b))
	p.mu.Unlock()
	if p.reply != nil {
		p.reply(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Add("X-Multi", "a")
	w.Header().Add("X-Multi", "b")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]string{"path": r.URL.RequestURI(), "host": r.Host})
}

func (p *platformRecorder) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.reqs)
}

func decode(t *testing.T, raw json.RawMessage) response {
	t.Helper()
	var r response
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return r
}

func TestUnitPlatformHTTPInProcess(t *testing.T) {
	f := newFixture(t, nil)
	s := f.r.Services(Execution{Worker: worker(), Deadline: time.Now().Add(time.Minute)})
	// Before the router is bound, platformHttp is not ready.
	_, err := call(t, s, ServicePlatform, "request", "GET", "/artifactory/api/repositories")
	refusedWith(t, err, MsgNotReady)

	h := &platformRecorder{}
	f.r.SetPlatformHandler(h)
	res := decode(t, mustCall(t, s, ServicePlatform, "request", "put",
		"/artifactory/api/storage/repo/a.txt?properties=a=b", map[string]any{"X-Extra": "1", "Authorization": "forged"}, map[string]int{"n": 1}))
	if res.Status != http.StatusCreated || res.Headers["x-multi"] != "a, b" || res.StatusText != "Created" {
		t.Fatalf("response = %+v", res)
	}
	data, _ := res.Data.(map[string]any)
	if data["path"] != "/artifactory/api/storage/repo/a.txt?properties=a=b" || data["host"] != "reg.example:8443" {
		t.Fatalf("data = %v", res.Data)
	}
	req := h.reqs[0]
	if req.Method != http.MethodPut || req.Header.Get("Authorization") != "Bearer token-1" ||
		req.Header.Get("X-Extra") != "1" || req.Header.Get("Content-Type") != "application/json" || h.body[0] != `{"n":1}` {
		t.Fatalf("request = %s %v body %q", req.Method, req.Header, h.body[0])
	}
	// A path without its slash, and an absolute URL on the base origin,
	// reach the same handler; a string body is sent as it is.
	mustCall(t, s, ServicePlatform, "request", "POST", "artifactory/api/x", nil, "a=b")
	mustCall(t, s, ServicePlatform, "request", "GET", "https://REG.example:8443/artifactory/api/y?z=1")
	if h.reqs[1].URL.Path != "/artifactory/api/x" || h.body[1] != "a=b" ||
		h.reqs[1].Header.Get("Content-Type") != "application/x-www-form-urlencoded" || h.reqs[2].URL.RequestURI() != "/artifactory/api/y?z=1" {
		t.Fatalf("requests %s %q, %s", h.reqs[1].URL, h.body[1], h.reqs[2].URL)
	}
	// One token served every call.
	if f.tokens.count() != 1 {
		t.Fatalf("%d tokens for one execution", f.tokens.count())
	}
	// A text body is a string; an error status is a response the helper
	// rejects.
	h.reply = func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, "denied")
	}
	if res := decode(t, mustCall(t, s, ServicePlatform, "request", "GET", "/x")); res.Status != 403 || res.Data != "denied" {
		t.Fatalf("403 = %+v", res)
	}
	// A body over MaxResponse is refused, and the handler stops writing.
	var written atomic.Int64
	h.reply = func(w http.ResponseWriter, _ *http.Request) {
		chunk := bytes.Repeat([]byte("x"), 1<<20)
		for range 10 {
			n, err := w.Write(chunk)
			written.Add(int64(n))
			if err != nil {
				return
			}
		}
	}
	_, err = call(t, s, ServicePlatform, "request", "GET", "/big")
	refusedWith(t, err, MsgResponseTooLarge)
	if written.Load() > MaxResponse {
		t.Fatalf("the recorder kept %d bytes", written.Load())
	}
	// An unknown call is refused.
	if _, err := call(t, s, "platform", "teleport"); err == nil {
		t.Fatal("an unknown method was answered")
	}
	if _, err := s.Call(t.Context(), ServicePlatform, "request", json.RawMessage(`{}`)); err == nil {
		t.Fatal("arguments that are not an array were answered")
	}
}

func TestUnitPlatformHTTPTestRunRefusesWrites(t *testing.T) {
	f := newFixture(t, nil)
	h := &platformRecorder{}
	f.r.SetPlatformHandler(h)
	s := f.r.Services(Execution{Worker: worker(), Test: true})
	for _, method := range []string{"POST", "put", "PATCH", "DELETE", "PROPFIND"} {
		_, err := call(t, s, ServicePlatform, "request", method, "/artifactory/api/x")
		refusedWith(t, err, MsgWriteRefused)
	}
	if h.count() != 0 || f.tokens.count() != 0 {
		t.Fatalf("a refused write reached the handler (%d) or issued a token (%d)", h.count(), f.tokens.count())
	}
	for _, method := range []string{"GET", "head", "OPTIONS", ""} {
		mustCall(t, s, ServicePlatform, "request", method, "/artifactory/api/x")
	}
	if h.count() != 4 {
		t.Fatalf("%d reads reached the handler, want 4", h.count())
	}
}

func TestUnitPlatformHTTPRefusesForeignOrigin(t *testing.T) {
	f := newFixture(t, nil)
	h := &platformRecorder{}
	f.r.SetPlatformHandler(h)
	s := f.r.Services(Execution{Worker: worker()})
	for _, endpoint := range []string{
		"https://other.example/artifactory/api/x", "//other.example/x", "http://reg.example:8443/x",
		"https://reg.example/x", "ftp://reg.example:8443/x", "https://u:p@reg.example:8443/x", "mailto:a@b",
	} {
		_, err := call(t, s, ServicePlatform, "request", "GET", endpoint)
		refusedWith(t, err, MsgForeignURL)
	}
	// Without base_url, paths are accepted and absolute URLs are not.
	g := newFixture(t, func(d *Deps) { d.BaseURL = "" })
	g.r.SetPlatformHandler(h)
	s = g.r.Services(Execution{Worker: worker()})
	_, err := call(t, s, ServicePlatform, "request", "GET", "http://localhost/x")
	refusedWith(t, err, MsgForeignURL)
	mustCall(t, s, ServicePlatform, "request", "GET", "/x")
	if h.count() != 1 || f.tokens.count() != 0 {
		t.Fatalf("%d requests reached the handler, %d tokens; want 1 and 0", h.count(), f.tokens.count())
	}
	if _, err := New(Deps{BaseURL: "reg.example"}); err == nil {
		t.Fatal("a base URL without a scheme was accepted")
	}
	if g.r.BaseURL() != "" || f.r.BaseURL() != "https://reg.example:8443" {
		t.Fatal("BaseURL is not the configured one")
	}
}

func TestUnitChainCarriedOnPlatformCalls(t *testing.T) {
	f := newFixture(t, nil)
	var seen workersapi.Chain
	f.r.SetPlatformHandler(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		seen = workersapi.ChainFrom(r.Context())
	}))
	outer := workersapi.Chain{"outer"}
	s := f.r.Services(Execution{Worker: worker(), Chain: outer})
	mustCall(t, s, ServicePlatform, "request", "GET", "/x")
	if len(seen) != 2 || seen[0] != "outer" || seen[1] != "w" || !seen.Contains("w") || len(outer) != 1 {
		t.Fatalf("chain = %v (caller's %v)", seen, outer)
	}
	if workersapi.ChainFrom(t.Context()) != nil {
		t.Fatal("a context without a chain carries one")
	}
}

// outerKey is a value an outer HTTP request's context carries, as chi's
// route context and the caller's principal are.
type outerKey struct{}

// TestUnitPlatformCallsDropTheOuterRequestsValues: an execution started by
// an HTTP request (execute, a test) calls the router with none of that
// request's context values, so chi routes the in-process request afresh,
// but with its cancellation and the chain (EXE-02).
func TestUnitPlatformCallsDropTheOuterRequestsValues(t *testing.T) {
	f := newFixture(t, nil)
	var (
		value    any
		chain    workersapi.Chain
		canceled bool
	)
	f.r.SetPlatformHandler(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		value, chain = r.Context().Value(outerKey{}), workersapi.ChainFrom(r.Context())
		select {
		case <-r.Context().Done():
			canceled = true
		default:
		}
	}))
	s := f.r.Services(Execution{Worker: worker()})
	ctx, cancel := context.WithCancel(context.WithValue(t.Context(), outerKey{}, "outer"))
	if _, err := s.Call(ctx, ServicePlatform, "request", json.RawMessage(`["GET","/x"]`)); err != nil {
		t.Fatal(err)
	}
	if value != nil || len(chain) != 1 || chain[0] != "w" || canceled {
		t.Fatalf("value %v, chain %v, canceled %v", value, chain, canceled)
	}
	cancel()
	if _, err := s.Call(ctx, ServicePlatform, "request", json.RawMessage(`["GET","/x"]`)); err == nil && !canceled {
		t.Fatal("the outer request's cancellation did not reach the call")
	}
}

// target is a test server standing in for an outbound host. It counts the
// requests it receives.
type target struct {
	*httptest.Server
	hits atomic.Int64
	port string
}

func newTarget(t *testing.T, h http.HandlerFunc) *target {
	t.Helper()
	tg := &target{}
	tg.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tg.hits.Add(1)
		h(w, r)
	}))
	t.Cleanup(tg.Close)
	u, _ := url.Parse(tg.URL)
	tg.port = u.Port()
	return tg
}

// resolver answers names from a table, counting lookups.
type resolver struct {
	names   map[string]string
	lookups atomic.Int64
}

func (r *resolver) lookup(_ context.Context, host string) ([]net.IPAddr, error) {
	r.lookups.Add(1)
	ip, ok := r.names[host]
	if !ok {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	return []net.IPAddr{{IP: net.ParseIP(ip)}}, nil
}

func axiosGet(t *testing.T, s *Services, rawURL string) (json.RawMessage, error) {
	t.Helper()
	return call(t, s, ServiceAxios, "request", map[string]any{"method": "get", "url": rawURL})
}

func TestUnitAxiosAllowList(t *testing.T) {
	tg := newTarget(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"q": r.URL.RawQuery, "host": r.Host, "ct": r.Header.Get("Content-Type")})
	})
	res := &resolver{names: map[string]string{
		"example.com": "127.0.0.1", "a.example.com": "127.0.0.1", "private.example": "10.0.0.1",
	}}
	// Empty: nothing is reached and nothing is resolved.
	f := newFixture(t, func(d *Deps) { d.lookup = res.lookup })
	_, err := axiosGet(t, f.r.Services(Execution{Worker: worker()}), "https://example.com")
	refusedWith(t, err, MsgHostRefused)
	if res.lookups.Load() != 0 || tg.hits.Load() != 0 {
		t.Fatalf("an empty allow-list resolved %d names and sent %d requests", res.lookups.Load(), tg.hits.Load())
	}

	// example.com allow-listed reaches the test server it resolves to (the
	// test lets loopback through to reach it).
	f = newFixture(t, func(d *Deps) {
		d.lookup, d.loopbackOK = res.lookup, true
		d.AllowList = []string{"EXAMPLE.com", "*.example.com:" + tg.port}
	})
	s := f.r.Services(Execution{Worker: worker()})
	out := decode(t, mustCall(t, s, ServiceAxios, "request", map[string]any{
		"method": "post", "url": "http://example.com:" + tg.port + "/p", "params": map[string]any{"a": 1, "b": []string{"x", "y"}},
		"data": map[string]int{"d": 1},
	}))
	data, _ := out.Data.(map[string]any)
	if out.Status != 200 || data["host"] != "example.com:"+tg.port || data["ct"] != "application/json" ||
		data["q"] != "a=1&b%5B%5D=x&b%5B%5D=y" {
		t.Fatalf("allowed request = %+v", out)
	}
	// *.example.com:port matches a subdomain on that port only.
	mustCall(t, s, ServiceAxios, "request", map[string]any{"url": "http://a.example.com:" + tg.port + "/"})
	before := tg.hits.Load()
	_, err = axiosGet(t, s, "http://a.example.com:1/")
	refusedWith(t, err, MsgHostRefused)
	_, err = axiosGet(t, s, "http://other.example:"+tg.port+"/")
	refusedWith(t, err, MsgHostRefused)
	if tg.hits.Load() != before {
		t.Fatal("a refused request reached the server")
	}

	// A host name entry does not grant private addresses; an exact-origin
	// entry does, for that origin alone.
	f = newFixture(t, func(d *Deps) {
		d.lookup = res.lookup
		d.AllowList = []string{"private.example", "https://svc.internal:8443"}
	})
	_, err = axiosGet(t, f.r.Services(Execution{Worker: worker()}), "http://private.example/")
	refusedWith(t, err, MsgHostRefused)
	for raw, want := range map[string][2]bool{
		"https://svc.internal:8443/x": {true, true},
		"https://SVC.internal:8443":   {true, true},
		"http://svc.internal:8443/":   {false, false},
		"https://svc.internal/":       {false, false},
		"http://private.example:9/":   {true, false},
	} {
		u, _ := url.Parse(raw)
		if ok, private := f.r.allowed(u); ok != want[0] || private != want[1] {
			t.Errorf("allowed(%s) = %v, %v; want %v", raw, ok, private, want)
		}
	}
	for _, bad := range [][]string{{"https://h/path"}, {"ftp://h"}, {"*."}, {"https://"}} {
		if _, err := New(Deps{AllowList: bad}); err == nil {
			t.Errorf("allow-list %q was accepted", bad)
		}
	}
	// Malformed configs and schemes other than http and https are refused.
	_, err = call(t, s, ServiceAxios, "request", "not an object")
	if err == nil {
		t.Fatal("a config that is not an object was sent")
	}
	_, err = axiosGet(t, s, "ftp://example.com/")
	refusedWith(t, err, MsgHostRefused)
}

func TestUnitAxiosRefusesLoopbackMetadataAndSelf(t *testing.T) {
	tg := newTarget(t, func(http.ResponseWriter, *http.Request) {})
	res := &resolver{names: map[string]string{"rebind.example": "127.0.0.1", "v6.example": "::1"}}
	self := "https://reg.example:8443"
	f := newFixture(t, func(d *Deps) {
		d.lookup = res.lookup
		d.AllowList = []string{
			"127.0.0.1", "localhost", "169.254.169.254", "::1", "rebind.example", "v6.example", "reg.example",
			"metadata.google.internal",
			// Exact origins grant private addresses, but never loopback.
			"http://rebind.example:" + tg.port, "http://127.0.0.1:" + tg.port,
		}
	})
	s := f.r.Services(Execution{Worker: worker()})
	for _, raw := range []string{
		"http://127.0.0.1:" + tg.port + "/", "http://localhost:" + tg.port + "/", "http://LOCALHOST./",
		"http://169.254.169.254/latest/meta-data/", "http://[::1]:" + tg.port + "/", "http://[::ffff:127.0.0.1]:" + tg.port + "/",
		"http://rebind.example:" + tg.port + "/", "http://v6.example/", "http://metadata.google.internal/",
		self + "/artifactory/api/system/ping", "https://REG.example:8443/",
	} {
		_, err := axiosGet(t, s, raw)
		refusedWith(t, err, MsgHostRefused)
		_, err = call(t, s, ServiceAxios, "forget", map[string]any{"url": raw})
		if raw != "http://rebind.example:"+tg.port+"/" && raw != "http://v6.example/" &&
			raw != "http://169.254.169.254/latest/meta-data/" && raw != "http://metadata.google.internal/" {
			refusedWith(t, err, MsgHostRefused)
		}
	}
	f.r.Close()
	if tg.hits.Load() != 0 {
		t.Fatalf("%d refused requests reached the server", tg.hits.Load())
	}
}

func TestUnitAxiosStatusRejects(t *testing.T) {
	var delay atomic.Bool
	tg := newTarget(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/missing":
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":"none"}`)
		case "/broken":
			w.WriteHeader(http.StatusBadGateway)
		case "/big":
			_, _ = w.Write(bytes.Repeat([]byte("x"), MaxResponse+1))
		case "/slow":
			if delay.Load() {
				time.Sleep(2 * time.Second)
			}
		}
	})
	res := &resolver{names: map[string]string{"example.com": "127.0.0.1"}}
	f := newFixture(t, func(d *Deps) { d.lookup, d.loopbackOK, d.AllowList = res.lookup, true, []string{"example.com"} })
	s := f.r.Services(Execution{Worker: worker()})
	base := "http://example.com:" + tg.port
	// Every status resolves on the server; the helper rejects outside 2xx.
	missing := decode(t, mustCall(t, s, ServiceAxios, "request", map[string]any{"url": base + "/missing"}))
	if missing.Status != 404 || missing.StatusText != "Not Found" {
		t.Fatalf("404 = %+v", missing)
	}
	if body, _ := missing.Data.(map[string]any); body["error"] != "none" {
		t.Fatalf("404 data = %v", missing.Data)
	}
	if broken := decode(t, mustCall(t, s, ServiceAxios, "request", map[string]any{"url": base + "/broken"})); broken.Status != 502 || broken.Data != "" {
		t.Fatalf("502 = %+v", broken)
	}
	_, err := axiosGet(t, s, base+"/big")
	refusedWith(t, err, MsgResponseTooLarge)
	delay.Store(true)
	_, err = call(t, s, ServiceAxios, "request", map[string]any{"url": base + "/slow", "timeout": 50})
	refusedWith(t, err, MsgTimeout)
	// A host that does not resolve is a network error.
	f = newFixture(t, func(d *Deps) { d.lookup, d.AllowList = res.lookup, []string{"unknown.example"} })
	_, err = axiosGet(t, f.r.Services(Execution{Worker: worker()}), "https://unknown.example/")
	refusedWith(t, err, MsgNetwork)
}

func TestUnitAxiosForget(t *testing.T) {
	release := make(chan struct{})
	received := make(chan string, 4)
	tg := newTarget(t, func(_ http.ResponseWriter, r *http.Request) {
		received <- r.Method + " " + r.URL.Path
		<-release
	})
	res := &resolver{names: map[string]string{"example.com": "127.0.0.1"}}
	f := newFixture(t, func(d *Deps) { d.lookup, d.loopbackOK, d.AllowList = res.lookup, true, []string{"example.com"} })
	s := f.r.Services(Execution{Worker: worker()})
	v := mustCall(t, s, ServiceAxios, "forget", map[string]any{"method": "post", "url": "http://example.com:" + tg.port + "/hook", "data": "x"})
	if string(v) != "null" {
		t.Fatalf("forget = %s, want null", v)
	}
	// The call returned while the server holds the request (or before it
	// received it): the execution never waited on the response.
	select {
	case got := <-received:
		if got != "POST /hook" {
			t.Fatalf("received %q", got)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the scheduled request never arrived")
	}
	close(release)
	// A host off the allow-list is refused at once, and nothing is sent.
	_, err := call(t, s, ServiceAxios, "forget", map[string]any{"url": "http://other.example/"})
	refusedWith(t, err, MsgHostRefused)
	// The outcome is logged at debug once the response arrives.
	for end := time.Now().Add(30 * time.Second); !strings.Contains(f.logs.String(), "worker fire-and-forget request sent"); {
		if time.Now().After(end) {
			t.Fatalf("the outcome was not logged:\n%s", f.logs.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	f.r.Close()
	if tg.hits.Load() != 1 {
		t.Fatalf("%d requests sent, want 1", tg.hits.Load())
	}
	// After Close, nothing more is scheduled.
	_, err = call(t, s, ServiceAxios, "forget", map[string]any{"url": "http://example.com:" + tg.port + "/"})
	refusedWith(t, err, MsgForgetBusy)
}

func TestUnitSecretsStagedAndNeverLogged(t *testing.T) {
	const marker = "MARKER"
	f := newFixture(t, nil)
	s := f.r.Services(Execution{Worker: worker()})
	get := func(s *Services, key string) string {
		t.Helper()
		return string(mustCall(t, s, ServiceSecrets, "get", key))
	}
	if got := get(s, "k"); got != `"saved-MARKER-secret"` {
		t.Fatalf("saved secret = %s", got)
	}
	if got := get(s, "none"); got != "" {
		t.Fatalf("unknown secret = %s, want nothing", got)
	}
	// A test's staged entries apply in order over the saved ones; an entry
	// without a value keeps the saved one.
	staged := "staged-" + marker
	s = f.r.Services(Execution{Worker: worker(), Test: true, StagedSecrets: []definitions.Entry{
		{Key: "k", Value: &staged}, {Key: "other", Remove: true}, {Key: "new", Value: &staged}, {Key: "new"},
	}})
	if got := get(s, "k"); got != `"staged-MARKER"` {
		t.Fatalf("staged secret = %s", got)
	}
	if got := get(s, "other"); got != "" {
		t.Fatalf("a secret marked for removal = %s", got)
	}
	if got := get(s, "new"); got != `"staged-MARKER"` {
		t.Fatalf("a staged secret with no saved value = %s", got)
	}
	// Staged entries apply only to a test run.
	s = f.r.Services(Execution{Worker: worker(), StagedSecrets: []definitions.Entry{{Key: "other", Remove: true}}})
	if got := get(s, "other"); got != `"x"` {
		t.Fatalf("a non-test run applied staged secrets: %s", got)
	}
	// Unsaved code and an unknown worker have no saved secrets.
	if got := get(f.r.Services(Execution{Test: true}), "k"); got != "" {
		t.Fatalf("unsaved code read %s", got)
	}
	if got := get(f.r.Services(Execution{Worker: model.Worker{Key: "unknown"}}), "k"); got != "" {
		t.Fatalf("an unknown worker read %s", got)
	}
	// A store failure answers a text without the value.
	g := newFixture(t, func(d *Deps) { d.Store = fakeStore{err: errors.New("unseal failed")} })
	_, err := call(t, g.r.Services(Execution{Worker: worker()}), ServiceSecrets, "get", "k")
	refusedWith(t, err, MsgSecretsUnavailable)
	// No log line and no error text carries a value.
	for _, out := range []string{f.logs.String(), g.logs.String(), err.Error()} {
		if strings.Contains(out, marker) {
			t.Fatalf("a secret value was logged or returned:\n%s", out)
		}
	}
	if !strings.Contains(g.logs.String(), "worker secrets unreadable") {
		t.Fatalf("the store failure was not logged:\n%s", g.logs.String())
	}
}

// TestUnitSecretsFromChain: a Chain's shared secret reaches the worker
// when the worker has no secret of that name, its own winning otherwise; a
// test's staged removal leaves the worker without its own, so the Chain's
// shows through; unsaved code reads its test's Chain; a Chain deleted
// since reads nothing; and a failure to read the Chain is refused without
// the value.
func TestUnitSecretsFromChain(t *testing.T) {
	const marker = "MARKER"
	f := newFixture(t, func(d *Deps) {
		d.Store = fakeStore{
			secrets: map[string]map[string]string{"w": {"k": "own", "other": "x"}},
			chains:  map[string]map[string]string{"c": {"k": "shared-k", "only": "shared-" + marker}},
		}
	})
	get := func(e Execution, key string) string {
		t.Helper()
		return string(mustCall(t, f.r.Services(e), ServiceSecrets, "get", key))
	}
	member := Execution{Worker: worker(), SharedChain: "c"}
	for key, want := range map[string]string{"k": `"own"`, "other": `"x"`, "only": `"shared-MARKER"`, "none": ""} {
		if got := get(member, key); got != want {
			t.Fatalf("member's %s = %s, want %s", key, got, want)
		}
	}
	removed := Execution{Worker: worker(), SharedChain: "c", Test: true, StagedSecrets: []definitions.Entry{
		{Key: "k", Remove: true},
	}}
	if got := get(removed, "k"); got != `"shared-k"` {
		t.Fatalf("a staged removal over a Chain = %s", got)
	}
	if got := get(Execution{Test: true, SharedChain: "c"}, "only"); got != `"shared-MARKER"` {
		t.Fatalf("unsaved code with a chainKey = %s", got)
	}
	if got := get(Execution{Worker: worker(), SharedChain: "gone"}, "only"); got != "" {
		t.Fatalf("a deleted Chain = %s", got)
	}
	g := newFixture(t, func(d *Deps) {
		d.Store = fakeStore{secrets: map[string]map[string]string{"w": {}}, chainErr: errors.New("unseal failed")}
	})
	_, err := call(t, g.r.Services(Execution{Worker: worker(), SharedChain: "c"}), ServiceSecrets, "get", "only")
	refusedWith(t, err, MsgSecretsUnavailable)
	if !strings.Contains(g.logs.String(), "chain secrets unreadable") || strings.Contains(g.logs.String(), marker) {
		t.Fatalf("the Chain's failure log:\n%s", g.logs.String())
	}
}
