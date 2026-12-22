package access_test

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	accesscrowd "github.com/weaveplatform/artifactweave/internal/access/adapters/crowd"
	nativeloginhttp "github.com/weaveplatform/artifactweave/internal/access/adapters/http/login"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/token"
	"github.com/weaveplatform/artifactweave/internal/app"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

// crowdSSOWorld is the runtime as serve opens it, on one backend, with its
// router served over a real loopback listener so the Crowd callback sees the
// browser's raw TCP peer, and the Crowd sign-in wired as serve wires it:
// the runtime's sign-in providers and callback adapters, with the approval
// clock and the Crowd revalidation clock one test clock.
type crowdSSOWorld struct {
	t     *testing.T
	rt    *app.Runtime
	srv   *httptest.Server
	h     http.Handler
	cfg   harness.Config
	clock *ssoClock
	model *accesstest.Crowd
	token map[string]string
}

func newCrowdSSOWorld(t *testing.T, backend string, nativeOn bool) *crowdSSOWorld {
	t.Helper()
	m := accesstest.StartCrowd(t, accesstest.CrowdOptions{AppName: crowdAppName, AppPassword: crowdSecret})
	for _, name := range []string{"alice", "bob"} {
		m.AddUser(name, crowdPasswords[name], name+"@crowd.example.test", true, "readers")
	}
	clock := &ssoClock{now: time.Now()}
	cfg := ldapWorldConfig(t, backend)
	cfg.NativeLogin.Enabled, cfg.NativeLogin.Origin = nativeOn, nativeOrigin
	opts := harness.AppOptions()
	opts.CrowdRootCAs, opts.CrowdTimeout, opts.CrowdNow = m.CertPool(), time.Second, clock.Now
	rt, err := app.OpenRuntime(t.Context(), cfg, slog.New(slog.DiscardHandler), opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := rt.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	ctx := t.Context()
	if err := rt.Store.Repos().Create(ctx, *repo.Defaults(&repo.Config{Key: "npm-login", Class: repo.Local, PackageType: repo.NPM})); err != nil {
		t.Fatal(err)
	}
	issued, err := rt.Tokens.Issue(ctx, token.Request{Username: "admin", ByAdmin: true})
	if err != nil {
		t.Fatal(err)
	}
	w := &crowdSSOWorld{t: t, rt: rt, clock: clock, model: m, token: bearerAuth(issued.AccessToken)}
	w.cfg = harness.Config{
		Store: rt.Store, Auth: rt.Auth, Tokens: rt.Tokens, Blobs: rt.Blobs, Keys: rt.Keys, LDAP: rt.LDAP,
		External: rt.External, Logger: slog.New(slog.DiscardHandler),
		NativeLoginEnabled: nativeOn, NativeLoginOrigin: nativeOrigin,
		NativeLoginSessionIdle: 30 * time.Minute, NativeLoginSessionLifetime: 8 * time.Hour,
		NPMLoginTokenExpiry: time.Hour, NativeLoginNow: clock.Now,
		SignInProviders: rt.SignIn, SignInAdapters: rt.SignInAdapters,
	}
	w.h = harness.Router(w.cfg)
	w.srv = httptest.NewServer(w.h)
	t.Cleanup(w.srv.Close)
	w.settings(nil)
	return w
}

// settings writes the Crowd settings through the Access API: enabled at
// the model, direct_authentication off, a 5-minute validation interval,
// with extra on top.
func (w *crowdSSOWorld) settings(extra map[string]any) {
	w.t.Helper()
	b := map[string]any{
		"enable_integration": true, "server_url": w.model.URL(), "application_name": crowdAppName,
		"password": crowdSecret, "session_validation_interval": 5, "auto_user_creation": true,
	}
	for k, v := range extra {
		b[k] = v
	}
	body, _ := json.Marshal(b)
	headers := map[string]string{"Authorization": w.token["Authorization"], "Content-Type": "application/json"}
	if rec := do(w.t, w.h, http.MethodPut, crowdPath, headers, string(body)); rec.Code != http.StatusOK {
		w.t.Fatal("crowd settings", rec.Code, rec.Body)
	}
}

// sessionCalls is how many requests the model's session/{token} resource
// has had, of every method.
func (w *crowdSSOWorld) sessionCalls() int { return w.model.Calls("session/{token}") }

func (w *crowdSSOWorld) noTokens() {
	w.t.Helper()
	// The administrator's own token is the only one.
	stored, _, err := w.rt.Store.Tokens().List(w.t.Context(), accesstest.TokenFilter{}, kernel.Page{Limit: 10})
	if err != nil || len(stored) != 1 {
		w.t.Fatal("token issued", len(stored), err)
	}
}

// crowdBrowser is one browser tab over the real listener. It reaches
// native_login.origin at the test server, as a reverse proxy would, keeps
// cookies by path, and holds the Crowd SSO cookie another Crowd application
// set.
type crowdBrowser struct {
	t            *testing.T
	w            *crowdSSOWorld
	page, poll   string
	jar          map[string]*http.Cookie
	csrf, action string
	complete     string
}

func (w *crowdSSOWorld) browser(crowdToken string) *crowdBrowser {
	nb := newNativeBrowser(w.t, w.h)
	b := &crowdBrowser{t: w.t, w: w, page: nb.page, poll: nb.poll, jar: map[string]*http.Cookie{}}
	if crowdToken != "" {
		b.jar["crowd.token_key"] = &http.Cookie{Name: "crowd.token_key", Value: crowdToken, Path: "/"}
	}
	return b
}

type ssoAnswer struct {
	code     int
	body     string
	location string
}

func (b *crowdBrowser) do(method, target string, form url.Values) ssoAnswer {
	b.t.Helper()
	u, err := url.Parse(strings.TrimPrefix(target, nativeOrigin))
	if err != nil {
		b.t.Fatal(err)
	}
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(b.t.Context(), method, b.w.srv.URL+u.String(), body)
	if err != nil {
		b.t.Fatal(err)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", nativeOrigin)
	}
	for _, c := range b.jar {
		if strings.HasPrefix(u.Path, c.Path) {
			req.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
		}
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		b.t.Fatal(err)
	}
	for _, c := range resp.Cookies() {
		if c.MaxAge < 0 {
			delete(b.jar, c.Name)
			continue
		}
		b.jar[c.Name] = c
	}
	if m := nativeCSRF.FindSubmatch(data); len(m) == 2 {
		b.csrf = string(m[1])
	}
	if m := nativeFormAction.FindSubmatch(data); len(m) == 2 {
		b.action = html.UnescapeString(string(m[1]))
	}
	return ssoAnswer{code: resp.StatusCode, body: string(data), location: resp.Header.Get("Location")}
}

func (b *crowdBrowser) post(target string, form url.Values) ssoAnswer {
	b.t.Helper()
	form.Set("csrf", b.csrf)
	return b.do(http.MethodPost, target, form)
}

func (b *crowdBrowser) open() ssoAnswer {
	b.t.Helper()
	a := b.do(http.MethodGet, b.page, nil)
	if a.code != http.StatusOK {
		b.t.Fatal("open", a.code, a.body)
	}
	return a
}

// choose picks "Sign in with Crowd" and follows the redirect to the
// callback, returning the callback's answer.
func (b *crowdBrowser) choose() ssoAnswer {
	b.t.Helper()
	a := b.post(b.page, url.Values{"action": {"sso"}, "provider": {accessapi.ExternalProvider{Kind: accessapi.ExternalCrowd, Name: "default"}.String()}})
	if a.code != http.StatusSeeOther || !strings.HasPrefix(a.location, nativeOrigin+accesscrowd.CallbackPath+"?state=") {
		b.t.Fatal("sign-in choice", a.code, a.location, a.body)
	}
	cb := b.do(http.MethodGet, a.location, nil)
	b.complete = cb.location
	return cb
}

// signIn runs the whole cookie sign-in and returns the consent page.
func (b *crowdBrowser) signIn(user string) ssoAnswer {
	b.t.Helper()
	b.open()
	if cb := b.choose(); cb.code != http.StatusSeeOther || !strings.HasPrefix(b.complete, nativeOrigin+"/ui/native-login/sso/complete?c=") {
		b.t.Fatal("callback", cb.code, cb.location, cb.body)
	}
	a := b.do(http.MethodGet, b.complete, nil)
	if a.code != http.StatusOK || !strings.Contains(a.body, "Signed in as "+user+" via Crowd") || b.jar["aw_sso_session"] == nil {
		b.t.Fatal("completion", a.code, a.body)
	}
	return a
}

func (b *crowdBrowser) approve() ssoAnswer {
	b.t.Helper()
	return b.post(b.action, url.Values{"action": {"approve"}})
}

func (b *crowdBrowser) redeem() (int, string) {
	b.t.Helper()
	a := b.do(http.MethodGet, b.poll, nil)
	var out struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal([]byte(a.body), &out)
	return a.code, out.Token
}

// tab is a new npm login in the same browser, sharing its SSO session.
func (b *crowdBrowser) tab() *crowdBrowser {
	n := b.w.browser("")
	for k, c := range b.jar {
		if k == "aw_sso_session" || k == "crowd.token_key" {
			n.jar[k] = c
		}
	}
	return n
}

// approveAgain approves a new npm login through the existing SSO session
// and returns whether it was approved.
func (b *crowdBrowser) approveAgain(user string) bool {
	b.t.Helper()
	n := b.tab()
	page := n.open()
	if !strings.Contains(page.body, "Signed in as "+user+" via Crowd") {
		return false
	}
	a := n.approve()
	if a.code != http.StatusOK {
		return false
	}
	code, raw := n.redeem()
	return code == http.StatusOK && raw != ""
}

func (w *crowdSSOWorld) whoami(raw, user string) {
	w.t.Helper()
	rec := do(w.t, w.h, http.MethodGet, "/artifactory/api/npm/npm-login/-/whoami", bearerAuth(raw), "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), user) {
		w.t.Fatal("token unusable", rec.Code, rec.Body)
	}
}

// TestAccCrowdSSONativeSignIn runs the approval page's "Sign in with Crowd"
// against the Crowd model, on SQLite and PostgreSQL, over a real loopback
// listener: the cookie sign-in reaching consent and a redeemed npm token,
// an unknown token refused, revalidation every session_validation_interval
// with the factor the callback sent, sign-out ending the Crowd session, the
// entry absent and its callback 404 while direct_authentication is on or
// native login is off, a transient user refused, the password form for a
// stored Crowd user, and one adapter mounted on two routers.
func TestAccCrowdSSONativeSignIn(t *testing.T) {
	t.Run("cookie", func(t *testing.T) {
		forBackends(t, func(t *testing.T, backend string) {
			w := newCrowdSSOWorld(t, backend, true)
			b := w.browser(w.model.IssueToken("alice"))
			if page := b.open(); !strings.Contains(page.body, "Sign in with Crowd") {
				t.Fatal("no Crowd entry", page.body)
			}
			b.signIn("alice")
			if a := b.approve(); a.code != http.StatusOK {
				t.Fatal("consent", a.code, a.body)
			}
			code, raw := b.redeem()
			if code != http.StatusOK || raw == "" {
				t.Fatal("redeem", code)
			}
			if code, again := b.redeem(); code == http.StatusOK && again != "" {
				t.Fatal("redeemed twice")
			}
			w.whoami(raw, "alice")
			u, err := w.rt.Store.Users().Get(t.Context(), "alice")
			if err != nil || u.Realm != "crowd" || u.Email != "alice@crowd.example.test" {
				t.Fatal("alice", u, err)
			}
		})
	})
	t.Run("unknown_token", func(t *testing.T) {
		forBackends(t, func(t *testing.T, backend string) {
			w := newCrowdSSOWorld(t, backend, true)
			expired := w.model.IssueToken("alice")
			w.model.ExpireToken(expired)
			for _, tok := range []string{"unknown-token", expired, ""} {
				b := w.browser(tok)
				b.open()
				// ID-03's Complete answers a provider's refusal with one
				// 401 page and spends the state.
				if cb := b.choose(); cb.code != http.StatusUnauthorized || !strings.Contains(cb.body, "Sign-in through the identity provider failed") {
					t.Fatal("token", tok, cb.code, cb.body)
				}
			}
			w.noTokens()
			if _, err := w.rt.Store.Users().Get(t.Context(), "alice"); !errors.Is(err, kernel.ErrNotFound) {
				t.Fatal("a refused cookie published alice", err)
			}
		})
	})
	t.Run("revalidate", func(t *testing.T) {
		forBackends(t, func(t *testing.T, backend string) {
			w := newCrowdSSOWorld(t, backend, true)
			tok := w.model.IssueToken("alice")
			b := w.browser(tok)
			b.signIn("alice")
			before := w.sessionCalls()
			if b.approve().code != http.StatusOK {
				t.Fatal("first approval")
			}
			if !b.approveAgain("alice") || w.sessionCalls() != before {
				t.Fatal("an approval within the interval asked Crowd", w.sessionCalls()-before)
			}
			// Past the interval: the next approval validates once, with the
			// callback's remote_address (the model refuses any other), and
			// the one after it not at all.
			w.clock.add(6 * time.Minute)
			if !b.approveAgain("alice") || w.sessionCalls() != before+1 {
				t.Fatal("past the interval", w.sessionCalls()-before)
			}
			if !b.approveAgain("alice") || w.sessionCalls() != before+1 {
				t.Fatal("right after a revalidation", w.sessionCalls()-before)
			}
			// Crowd refusing the token ends the session.
			w.model.ExpireToken(tok)
			w.clock.add(6 * time.Minute)
			if b.approveAgain("alice") {
				t.Fatal("a session Crowd refused approved a login")
			}
			if b.approveAgain("alice") {
				t.Fatal("the refused session lived on")
			}
		})
	})
	t.Run("sign_out", func(t *testing.T) {
		forBackends(t, func(t *testing.T, backend string) {
			w := newCrowdSSOWorld(t, backend, true)
			tok := w.model.IssueToken("alice")
			b := w.browser(tok)
			b.signIn("alice")
			if a := b.post(b.action, url.Values{"action": {"logout"}}); a.code != http.StatusOK {
				t.Fatal("logout", a.code, a.body)
			}
			// Signing out ended the Crowd session too
			// (DELETE /session/{token}): the same Crowd cookie no longer
			// signs in.
			again := w.browser(tok)
			again.open()
			if cb := again.choose(); cb.code != http.StatusUnauthorized {
				t.Fatal("the Crowd session outlived the sign-out", cb.code, cb.body)
			}
		})
	})
	t.Run("disabled", func(t *testing.T) {
		forBackends(t, func(t *testing.T, backend string) {
			w := newCrowdSSOWorld(t, backend, true)
			w.settings(map[string]any{"direct_authentication": true})
			b := w.browser(w.model.IssueToken("alice"))
			if page := b.open(); strings.Contains(page.body, "Sign in with Crowd") {
				t.Fatal("the Crowd entry under direct_authentication", page.body)
			}
			before := w.sessionCalls()
			if a := b.do(http.MethodGet, accesscrowd.CallbackPath+"?state=x", nil); a.code != http.StatusNotFound {
				t.Fatal("callback under direct_authentication", a.code)
			}
			off := newCrowdSSOWorld(t, backend, false)
			// With native login off no callback is mounted: an anonymous
			// request is challenged like any unknown path, and an
			// authenticated one finds nothing.
			if rec := do(t, off.h, http.MethodGet, accesscrowd.CallbackPath+"?state=x", nil, ""); rec.Code != http.StatusUnauthorized {
				t.Fatal("anonymous callback with native login off", rec.Code)
			}
			// A token, as enabling Crowd turned internal passwords off.
			if rec := do(t, off.h, http.MethodGet, accesscrowd.CallbackPath+"?state=x", off.token, ""); rec.Code != http.StatusNotFound {
				t.Fatal("callback with native login off", rec.Code)
			}
			if w.sessionCalls() != before || off.sessionCalls() != 0 {
				t.Fatal("a disabled callback asked Crowd")
			}
		})
	})
	t.Run("transient", func(t *testing.T) {
		forBackends(t, func(t *testing.T, backend string) {
			w := newCrowdSSOWorld(t, backend, true)
			w.settings(map[string]any{"auto_user_creation": false})
			b := w.browser(w.model.IssueToken("bob"))
			b.open()
			// The callback publishes bob as transient; ID-03's completion
			// refuses him the approval.
			if cb := b.choose(); cb.code != http.StatusSeeOther {
				t.Fatal("callback", cb.code, cb.body)
			}
			if a := b.do(http.MethodGet, b.complete, nil); a.code != http.StatusBadRequest ||
				!strings.Contains(a.body, "not stored in artifactweave") {
				t.Fatal("transient", a.code, a.body)
			}
			w.noTokens()
		})
	})
	t.Run("password_form", func(t *testing.T) {
		forBackends(t, func(t *testing.T, backend string) {
			w := newCrowdSSOWorld(t, backend, true)
			if err := w.rt.Store.Users().Create(t.Context(), accesstest.User{Name: "bob", Realm: "crowd", Groups: []string{"readers"}}); err != nil {
				t.Fatal(err)
			}
			b := w.browser("")
			b.open()
			a := b.post(b.page, url.Values{"action": {"login"}, "username": {"bob"}, "password": {crowdPasswords["bob"]}})
			if a.code != http.StatusOK || !strings.Contains(a.body, "Signed in as bob") {
				t.Fatal("password form", a.code, a.body)
			}
			if a := b.approve(); a.code != http.StatusOK {
				t.Fatal("consent", a.code, a.body)
			}
			code, raw := b.redeem()
			if code != http.StatusOK || raw == "" {
				t.Fatal("redeem", code)
			}
			w.whoami(raw, "bob")
		})
	})
	t.Run("mount_once", func(t *testing.T) {
		forBackends(t, func(t *testing.T, backend string) {
			w := newCrowdSSOWorld(t, backend, true)
			if err := nativeloginhttp.CheckAdapters(w.cfg.SignInAdapters); err != nil {
				t.Fatal(err)
			}
			second := harness.Router(w.cfg)
			// Mounting twice on one router is tolerated (the adapter keeps
			// one route per router), and each router serves its own.
			r := chi.NewRouter()
			w.cfg.SignInAdapters[0].Mount(r, nil)
			w.cfg.SignInAdapters[0].Mount(r, nil)
			for _, h := range []http.Handler{w.h, second} {
				// No Crowd cookie: the callback is mounted and refuses.
				rec := do(t, h, http.MethodGet, accesscrowd.CallbackPath+"?state=x", nil, "")
				if rec.Code != http.StatusUnauthorized {
					t.Fatal("the callback is not mounted on every router", rec.Code, rec.Body)
				}
			}
		})
	})
}
