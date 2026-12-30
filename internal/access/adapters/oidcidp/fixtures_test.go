package oidcidp

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/adapters/http/login"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/oauth"
)

const (
	testOrigin   = "https://aw.example"
	testClientID = "artifactweave"
	// testSecret is the client secret every fixture provider is registered
	// with; no error, page or log may ever hold it.
	testSecret = "client-secret-fixture-4f1c"
)

// settingsSource is an oauth.Source a test edits between requests.
type settingsSource struct {
	mu   sync.Mutex
	snap oauth.Snapshot
	err  error
}

// fail makes every later Snapshot answer err.
func (s *settingsSource) fail(err error) { s.mu.Lock(); s.err = err; s.mu.Unlock() }

func (s *settingsSource) Snapshot(context.Context) (oauth.Snapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return oauth.Snapshot{}, s.err
	}
	out := s.snap
	out.Providers = append([]oauth.Provider(nil), s.snap.Providers...)
	return out, nil
}

// put stores p, replacing the provider of its name, under a new revision,
// as an administrator's write does.
func (s *settingsSource) put(p oauth.Provider) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p.Revision = rand.Text()
	for i, have := range s.snap.Providers {
		if have.Name == p.Name {
			s.snap.Providers[i] = p
			return
		}
	}
	s.snap.Providers = append(s.snap.Providers, p)
}

// general writes the switches under a new revision.
func (s *settingsSource) general(g accessapi.OAuthGeneral) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.snap.General = oauth.General{OAuthGeneral: g, Revision: rand.Text()}
}

// retype changes name's type and keeps its revision, which no
// administrator's write does, so a test sees the record's type checked on
// its own.
func (s *settingsSource) retype(name, kind string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.snap.Providers {
		if s.snap.Providers[i].Name == name {
			s.snap.Providers[i].Type = kind
		}
	}
}

func (s *settingsSource) remove(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, have := range s.snap.Providers {
		if have.Name == name {
			s.snap.Providers = append(s.snap.Providers[:i], s.snap.Providers[i+1:]...)
			return
		}
	}
}

// completion is what one callback handed Complete.
type completion struct {
	c   login.Completion
	err error
}

// clock is a SignIn clock a test moves, or stops at a time.
type clock struct {
	mu      sync.Mutex
	offset  time.Duration
	stopped time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.stopped.IsZero() {
		return c.stopped
	}
	return time.Now().Add(c.offset)
}

// stop holds the clock at t, for a case a second of real time would change.
func (c *clock) stop(t time.Time) {
	c.mu.Lock()
	c.stopped = t
	c.mu.Unlock()
}

func (c *clock) set(d time.Duration) {
	c.mu.Lock()
	c.offset = d
	c.mu.Unlock()
}

// world is a SignIn over a settingsSource, mounted on a chi router whose
// Complete records each completion, with a browser that trusts the given
// fixture CAs and a client that trusts them too.
type world struct {
	t       *testing.T
	src     *settingsSource
	si      *SignIn
	r       chi.Router
	clock   *clock
	browser *http.Client
	logs    *syncWriter

	mu   sync.Mutex
	done []completion
	// sessions are the browser sessions back-channel logout may end.
	sessions []accessapi.SSOSession
}

// end is the world's login.EndSessions over w.sessions.
func (w *world) end(provider accessapi.ExternalProvider, match func(accessapi.SSOSession) bool) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	kept, n := w.sessions[:0], 0
	for _, s := range w.sessions {
		if s.Provider == provider && match(s) {
			n++
			continue
		}
		kept = append(kept, s)
	}
	w.sessions = kept
	return n
}

func newWorld(t *testing.T, cas ...[]byte) *world {
	t.Helper()
	return newWorldWith(t, nil, cas...)
}

// newWorldWith builds the world with wrap applied to the registered
// client's transport, for a test that counts its calls. cas are the PEM
// CAs of the fixtures the client and the browser trust.
func newWorldWith(t *testing.T, wrap func(http.RoundTripper) http.RoundTripper, cas ...[]byte) *world {
	t.Helper()
	roots := x509.NewCertPool()
	for _, ca := range cas {
		if !roots.AppendCertsFromPEM(ca) {
			t.Fatal("no CA in PEM")
		}
	}
	client := NewClient(Options{RootCAs: roots})
	if wrap != nil {
		client.Transport = wrap(client.Transport)
	}
	w := &world{
		t: t, src: &settingsSource{}, clock: &clock{}, logs: &syncWriter{w: &bytes.Buffer{}},
		browser: &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}}},
	}
	w.src.general(accessapi.OAuthGeneral{EnableIntegration: true, PersistUsers: true})
	w.si = New(Config{
		Settings: w.src, SignIn: true, Origin: testOrigin, Client: client, Now: w.clock.now,
		Log: slog.New(slog.NewTextHandler(w.logs, nil)),
	})
	w.r = chi.NewRouter()
	w.si.MountEnding(w.r, w.complete, w.end)
	return w
}

// syncWriter serialises writes to a buffer.
type syncWriter struct {
	mu sync.Mutex
	w  *bytes.Buffer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p) //nolint:wrapcheck // a buffer's write
}

// logged is what the world's logger received.
func (w *world) logged() string {
	w.logs.mu.Lock()
	defer w.logs.mu.Unlock()
	return w.logs.w.String()
}

func (w *world) complete(rw http.ResponseWriter, _ *http.Request, c login.Completion, err error) {
	w.mu.Lock()
	w.done = append(w.done, completion{c: c, err: err})
	w.mu.Unlock()
	if err != nil {
		rw.WriteHeader(http.StatusUnauthorized)
		_, _ = rw.Write([]byte("sign-in failed"))
		return
	}
	rw.WriteHeader(http.StatusOK)
}

// provider is the login.Provider name the world offers now.
func (w *world) provider(name string) login.Provider {
	w.t.Helper()
	for _, p := range w.si.Providers(w.t.Context()) {
		if p.Ref().Name == name {
			return p
		}
	}
	w.t.Fatalf("no provider %s", name)
	return nil
}

// begin starts a sign-in through name and returns its state and the
// authorization URL.
func (w *world) begin(name string) (string, string) {
	w.t.Helper()
	state := rand.Text()
	u, err := w.provider(name).Redirect(w.t.Context(), state)
	if err != nil {
		w.t.Fatal(err)
	}
	return state, u
}

// serve sends the browser's GET of target, a callback URL on testOrigin,
// to the router and returns the completion it produced and its answer.
func (w *world) serve(target string) (completion, *httptest.ResponseRecorder) {
	w.t.Helper()
	u, err := url.Parse(target)
	if err != nil || u.Scheme+"://"+u.Host != testOrigin {
		w.t.Fatalf("callback %q is not on %s: %v", target, testOrigin, err)
	}
	rec := httptest.NewRecorder()
	w.r.ServeHTTP(rec, httptest.NewRequestWithContext(w.t.Context(), http.MethodGet, u.RequestURI(), nil))
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.done) == 0 {
		w.t.Fatalf("no completion for %s: %d %s", target, rec.Code, rec.Body)
	}
	last := w.done[len(w.done)-1]
	w.done = w.done[:0]
	return last, rec
}

// signIn runs a whole sign-in through name, with the IdP's browser step
// done by sign, and returns the completion.
func (w *world) signIn(name string, sign func(context.Context, *http.Client, string) (*url.URL, error)) completion {
	w.t.Helper()
	_, u := w.begin(name)
	back, err := sign(w.t.Context(), w.browser, u)
	if err != nil {
		w.t.Fatal(err)
	}
	c, _ := w.serve(back.String())
	return c
}

// noLeak fails when s holds the client secret or any of more.
func noLeak(t *testing.T, what, s string, more ...string) {
	t.Helper()
	for _, secret := range append([]string{testSecret}, more...) {
		if secret != "" && strings.Contains(s, secret) {
			t.Fatalf("%s holds %q: %s", what, secret, s)
		}
	}
}

// openIDProvider is an openId provider at the in-process issuer p.
func openIDProvider(name string, p *accesstest.OIDCProvider) oauth.Provider {
	p.Client(testClientID, testSecret, testOrigin+CallbackPath)
	return oauth.Provider{
		OAuthProvider: accessapi.OAuthProvider{
			Name: name, Enabled: true, Type: oauth.TypeOpenID, ClientID: testClientID,
			AuthURL: p.URL() + "/authorize", TokenURL: p.URL() + "/token", APIURL: p.URL() + "/userinfo",
		},
		Secret: oauth.SecretOf(testSecret),
	}
}

// modelProvider is a provider of the model's type at the model m.
func modelProvider(name string, m *accesstest.OAuthProvider, domain string) oauth.Provider {
	m.Client(testClientID, testSecret)
	return oauth.Provider{
		OAuthProvider: accessapi.OAuthProvider{
			Name: name, Enabled: true, Type: string(m.Kind()), ClientID: testClientID,
			AuthURL: m.AuthURL(), TokenURL: m.TokenURL(), APIURL: m.APIURL(), Domain: domain,
		},
		Secret: oauth.SecretOf(testSecret),
	}
}
