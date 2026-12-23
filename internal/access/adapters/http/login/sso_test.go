package login

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
)

const (
	testOrigin = "https://login.example"
	idpOrigin  = "https://idp.example"
	// todayCSP is the password page's policy, which no provider may change.
	todayCSP = "default-src 'none'; form-action 'self' http://localhost:10000 http://localhost:10001 http://localhost:10002 " +
		"http://localhost:10003 http://localhost:10004 http://localhost:10005 http://localhost:10006 http://localhost:10007 " +
		"http://localhost:10008 http://localhost:10009 http://localhost:10010; frame-ancestors 'none'; base-uri 'none'"
)

var errIdP = errors.New("model IdP refused")

// fakeProvider is a provider whose answers a test sets.
type fakeProvider struct {
	ref         accessapi.ExternalProvider
	label       string
	off         bool
	origins     []string
	redirect    string
	redirectErr error
	logout      string
}

func (p *fakeProvider) Ref() accessapi.ExternalProvider { return p.ref }
func (p *fakeProvider) Label() string                   { return p.label }
func (p *fakeProvider) Available(context.Context) bool  { return !p.off }
func (p *fakeProvider) Origins(context.Context) []string {
	return p.origins
}

func (p *fakeProvider) Redirect(_ context.Context, state string) (string, error) {
	if p.redirect != "" {
		return p.redirect, p.redirectErr
	}
	return idpOrigin + "/authorize?state=" + state, p.redirectErr
}
func (p *fakeProvider) LogoutURL(context.Context) string { return p.logout }

func saml(name string) *fakeProvider {
	return &fakeProvider{
		ref: accessapi.ExternalProvider{Kind: accessapi.ExternalSAML, Name: name}, label: "Corp " + name,
		origins: []string{idpOrigin}, logout: idpOrigin + "/logout",
	}
}

// revalidating and signingOut add the optional interfaces.
type revalidating struct {
	*fakeProvider
	err   error
	calls int
}

func (p *revalidating) Revalidate(_ context.Context, s accessapi.SSOSession) (accessapi.SSOSession, error) {
	p.calls++
	s.ProviderState = "revalidated"
	return s, p.err
}

type signingOut struct {
	*fakeProvider
	err   error
	calls int
}

func (p *signingOut) SignOut(context.Context, accessapi.SSOSession) error { p.calls++; return p.err }

// source is a mutable provider list, read per request.
type source struct {
	mu sync.Mutex
	ps []Provider
}

func (s *source) set(ps ...Provider) { s.mu.Lock(); s.ps = ps; s.mu.Unlock() }
func (s *source) list(context.Context) []Provider {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Provider(nil), s.ps...)
}

// fakeAdapter serves one callback pattern, finding its provider by name at
// request time, and guards its mounting per router.
type fakeAdapter struct {
	routes  []Route
	src     *source
	mu      sync.Mutex
	mounted map[chi.Router]int
}

func (a *fakeAdapter) Callbacks() []Route { return a.routes }

func (a *fakeAdapter) Mount(r chi.Router, complete Complete) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.mounted == nil {
		a.mounted = map[chi.Router]int{}
	}
	if a.mounted[r] > 0 {
		return
	}
	a.mounted[r]++
	for _, rt := range a.routes {
		r.Method(rt.Method, rt.Path, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			name := chi.URLParam(r, "name")
			for _, p := range usable(r.Context(), a.src.list) {
				if p.Ref().Name == name {
					complete(w, r, Completion{State: r.URL.Query().Get("state"), Assertion: accessapi.ExternalAssertion{Provider: p.Ref(), Username: "alice"}}, nil)
					return
				}
			}
			complete(w, r, Completion{State: r.URL.Query().Get("state")}, errIdP)
		}))
	}
}

// ending is an Adapter that is also an Ender: Handler.Mount gives it the
// router's session service.
type ending struct {
	*fakeAdapter
	plain int
}

func (e *ending) Mount(chi.Router, Complete) { e.plain++ }

func (e *ending) MountEnding(r chi.Router, _ Complete, end EndSessions) {
	r.Post(testCallback, func(w http.ResponseWriter, req *http.Request) {
		end(accessapi.ExternalProvider{Kind: accessapi.ExternalOAuth, Name: chi.URLParam(req, "name")},
			func(accessapi.SSOSession) bool { return true })
		w.WriteHeader(http.StatusOK)
	})
}

// sessionLogout is a provider whose logout URL names the session.
type sessionLogout struct{ *fakeProvider }

func (p sessionLogout) SessionLogoutURL(_ context.Context, s accessapi.SSOSession) string {
	return idpOrigin + "/end?hint=" + s.ProviderState
}

func TestUnitNativeLoginProviderEndsSessions(t *testing.T) {
	f := &fakeLogin{}
	e := &ending{fakeAdapter: &fakeAdapter{routes: []Route{{http.MethodPost, testCallback}}, src: &source{}}}
	h := Handler{Service: f, Origin: testOrigin, Adapters: []Adapter{e}}
	w := request(t, h, http.MethodPost, "/ui/native-login/sso/test/corp", "", "")
	if w.Code != http.StatusOK || e.plain != 0 || len(f.providerEnded) != 1 || f.providerEnded[0].Name != "corp" {
		t.Fatal(w.Code, e.plain, f.providerEnded)
	}
	if !h.Public(httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/ui/native-login/sso/test/corp", nil)) {
		t.Fatal("the provider's callback is not public")
	}
}

func TestUnitRegisteredSessionLogout(t *testing.T) {
	p := sessionLogout{saml("corp")}
	far := sessionLogout{saml("far")}
	far.origins = []string{"https://elsewhere.example"}
	src := &source{}
	src.set(p, far)
	g := Registered{Source: src.list}
	if got := g.LogoutURL(t.Context(), accessapi.SSOSession{Provider: p.ref, ProviderState: "tok"}); got != idpOrigin+"/end?hint=tok" {
		t.Fatal(got)
	}
	if got := g.LogoutURL(t.Context(), accessapi.SSOSession{Provider: far.ref, ProviderState: "tok"}); got != "" {
		t.Fatal("outside Origins", got)
	}
}

const testCallback = "/ui/native-login/sso/test/{name}"

func ssoHandler(f *fakeLogin, ps ...Provider) (Handler, *source, *fakeAdapter) {
	src := &source{}
	src.set(ps...)
	ad := &fakeAdapter{routes: []Route{{http.MethodGet, testCallback}}, src: src}
	return Handler{Service: f, Origin: testOrigin, Providers: src.list, Adapters: []Adapter{ad}, SessionLifetime: 8 * time.Hour}, src, ad
}

func cookieNamed(w *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range w.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func TestUnitNativeLoginSSOHTTP(t *testing.T) {
	f := &fakeLogin{page: accessapi.NativePage{Session: "cookie", CSRF: "csrf", Client: "npm", Browser: "handle/+="}}
	corp := saml("corp")
	other := &fakeProvider{ref: accessapi.ExternalProvider{Kind: accessapi.ExternalOAuth, Name: "gh"}, label: "GitHub", origins: []string{"https://github.example"}}
	h, _, _ := ssoHandler(f, corp, other)

	t.Run("sign_in_page", func(t *testing.T) {
		w := request(t, h, "GET", pagePath+"?request=b", "", "")
		body := w.Body.String()
		if w.Code != 200 || !strings.Contains(body, `value="saml:corp">Sign in with Corp corp</button>`) || !strings.Contains(body, "Sign in with GitHub") ||
			!strings.Contains(body, `name="password"`) {
			t.Fatal(w.Code, body)
		}
		if got := w.Header().Get("Content-Security-Policy"); got != strings.Replace(todayCSP, "10010;", "10010 "+idpOrigin+" https://github.example;", 1) {
			t.Fatal("provider page CSP", got)
		}
		if !strings.Contains(body, `action="/ui/native-login?request=handle%2f%2b%3d"`) {
			t.Fatal("form target", body)
		}
	})
	t.Run("choose_provider", func(t *testing.T) {
		w := request(t, h, "POST", pagePath+"?request=b", "action=sso&csrf=csrf&provider=saml:corp", testOrigin)
		if w.Code != 303 || w.Header().Get("Location") != idpOrigin+"/authorize?state=state" {
			t.Fatal(w.Code, w.Header())
		}
		c := cookieNamed(w, stateCookieName)
		if c == nil || c.Value != "state-cookie" || !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || c.Path != "/ui/" || c.MaxAge != 300 {
			t.Fatal("state cookie", c)
		}
	})
	t.Run("refusals", func(t *testing.T) {
		begun := len(f.begun)
		for _, tc := range []struct{ body, origin string }{
			{"action=sso&csrf=csrf&provider=saml:corp", "https://evil.example"},
			{"action=sso&csrf=forged&provider=saml:corp", testOrigin},
			{"action=sso&csrf=csrf&provider=saml:missing", testOrigin},
			{"action=sso&csrf=csrf&provider=corp", testOrigin},
			{"action=sso&csrf=csrf", testOrigin},
		} {
			w := request(t, h, "POST", pagePath+"?request=b", tc.body, tc.origin)
			if w.Code != 400 || cookieNamed(w, stateCookieName) != nil {
				t.Fatal("refused sign-in", tc, w.Code, w.Header())
			}
		}
		corp.off = true
		if w := request(t, h, "POST", pagePath+"?request=b", "action=sso&csrf=csrf&provider=saml:corp", testOrigin); w.Code != 400 {
			t.Fatal("unavailable provider chosen", w.Code)
		}
		corp.off = false
		if len(f.begun) != begun {
			t.Fatal("unknown provider reached BeginSSO", f.begun)
		}
	})
	t.Run("redirect_outside_origins", func(t *testing.T) {
		for _, tc := range []struct {
			redirect string
			err      error
		}{{"https://evil.example/authorize", nil}, {"https://idp.example.evil.example/", nil}, {"https://user@idp.example/", nil}, {"/relative", nil}, {"", errIdP}} {
			corp.redirect, corp.redirectErr, f.cancelled = tc.redirect, tc.err, nil
			w := request(t, h, "POST", pagePath+"?request=b", "action=sso&csrf=csrf&provider=saml:corp", testOrigin)
			if w.Code != 400 || cookieNamed(w, stateCookieName) != nil || len(f.cancelled) != 1 || f.cancelled[0] != "state" {
				t.Fatal("redirect", tc, w.Code, f.cancelled)
			}
		}
		corp.redirect, corp.redirectErr = "", nil
	})
	t.Run("callback", func(t *testing.T) {
		w := request(t, h, "GET", "/ui/native-login/sso/test/corp?state=s", "", "")
		if w.Code != 303 || w.Header().Get("Location") != testOrigin+completePath+"?c=completion" || f.completed != "s/alice" {
			t.Fatal(w.Code, w.Header(), f.completed)
		}
		f.cancelled = nil
		if w := request(t, h, "GET", "/ui/native-login/sso/test/missing?state=s2", "", ""); w.Code != 401 || len(f.cancelled) != 1 ||
			w.Header().Get("Location") != "" || !strings.Contains(w.Body.String(), "failed") {
			t.Fatal("provider refusal", w.Code, w.Header(), f.cancelled)
		}
		f.ssoErr = accessapi.ErrNativeLogin
		if w := request(t, h, "GET", "/ui/native-login/sso/test/corp?state=s", "", ""); w.Code != 400 || w.Header().Get("Location") != "" {
			t.Fatal("replayed state", w.Code, w.Header())
		}
		f.ssoErr = nil
	})
	t.Run("completion_page", func(t *testing.T) {
		f.page = accessapi.NativePage{Session: "rotated", CSRF: "csrf2", Client: "npm", Browser: "handle", User: "alice", Provider: corp.ref, SSOCookie: "sso-cookie"}
		w := request(t, h, "GET", completePath+"?c=completion", "", "")
		body := w.Body.String()
		if w.Code != 200 || !strings.Contains(body, "Signed in as alice via Corp corp") || !strings.Contains(body, `action="/ui/native-login?request=handle"`) ||
			strings.Contains(body, `value="sso"`) {
			t.Fatal(w.Code, body)
		}
		s := cookieNamed(w, sessionCookieName)
		if s == nil || s.Value != "sso-cookie" || !s.HttpOnly || !s.Secure || s.SameSite != http.SameSiteStrictMode || s.Path != pagePath || s.MaxAge != 8*3600 {
			t.Fatal("session cookie", s)
		}
		if c := cookieNamed(w, stateCookieName); c == nil || c.MaxAge >= 0 || c.Path != "/ui/" {
			t.Fatal("state cookie kept", c)
		}
		if c := cookieNamed(w, cookieName); c == nil || c.Value != "rotated" || c.SameSite != http.SameSiteStrictMode || c.Path != pagePath {
			t.Fatal("approval cookie", c)
		}
		if got := w.Header().Get("Content-Security-Policy"); got != strings.Replace(todayCSP, "10010;", "10010 "+idpOrigin+";", 1) {
			t.Fatal("SSO-bound CSP", got)
		}
		h.SessionLifetime = 0
		if s := cookieNamed(request(t, h, "GET", completePath+"?c=completion", "", ""), sessionCookieName); s == nil || s.MaxAge != int(defaultSessionLifetime/time.Second) {
			t.Fatal("default lifetime", s)
		}
		h.SessionLifetime = 8 * time.Hour
		for _, err := range []error{accessapi.ErrNativeLogin, accessapi.ErrNativeTransient} {
			f.ssoErr = err
			w := request(t, h, "GET", completePath+"?c=completion", "", "")
			if w.Code != 400 || cookieNamed(w, sessionCookieName) != nil {
				t.Fatal("finish refusal", err, w.Code)
			}
			if transient := strings.Contains(w.Body.String(), "ask an administrator to create it"); transient != errors.Is(err, accessapi.ErrNativeTransient) {
				t.Fatal("transient message", err, w.Body)
			}
		}
		f.ssoErr = nil
		if w := request(t, h, "HEAD", completePath, "", ""); w.Code != 405 {
			t.Fatal("HEAD", w.Code)
		}
	})
	t.Run("sign_out", func(t *testing.T) {
		f.logout, f.ended = idpOrigin+"/logout", true
		r := httptest.NewRequestWithContext(t.Context(), "POST", pagePath+"?request=handle", strings.NewReader("action=logout&csrf=csrf2"))
		r.Header.Set("Origin", testOrigin)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "sso-cookie"})
		router := chi.NewRouter()
		h.Mount(router)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if w.Code != 303 || w.Header().Get("Location") != idpOrigin+"/logout" || f.ssoSession != "sso-cookie" {
			t.Fatal(w.Code, w.Header(), f.ssoSession)
		}
		if c := cookieNamed(w, sessionCookieName); c == nil || c.MaxAge >= 0 {
			t.Fatal("session cookie not cleared", c)
		}
		f.logout, f.ended = "", false
		w = request(t, h, "POST", pagePath+"?request=handle", "action=logout&csrf=csrf2", testOrigin)
		if w.Code != 200 || cookieNamed(w, sessionCookieName) != nil || !strings.Contains(w.Body.String(), "Signed out") {
			t.Fatal("password sign-out touched the SSO session", w.Code, w.Header())
		}
		f.ended = true
		if w = request(t, h, "POST", pagePath+"?request=handle", "action=logout&csrf=csrf2", testOrigin); w.Code != 200 || cookieNamed(w, sessionCookieName) == nil {
			t.Fatal("ended session cookie kept", w.Code, w.Header())
		}
		f.ended = false
	})
	t.Run("no_providers", func(t *testing.T) {
		f.page = accessapi.NativePage{Session: "cookie", CSRF: "csrf", Client: "npm", Browser: "b"}
		for _, off := range []Handler{{Service: f, Origin: testOrigin}, func() Handler { h, _, _ := ssoHandler(f); return h }()} {
			w := request(t, off, "GET", pagePath+"?request=b", "", "")
			body := w.Body.String()
			if w.Code != 200 || strings.Contains(body, `value="sso"`) || strings.Contains(body, `name="provider"`) || w.Header().Get("Content-Security-Policy") != todayCSP {
				t.Fatal(w.Code, w.Header(), body)
			}
		}
	})
	t.Run("approved_page_keeps_policy", func(t *testing.T) {
		f.page = accessapi.NativePage{Session: "cookie", CSRF: "csrf", Client: "npm", Browser: "b", Approved: true}
		w := request(t, h, "GET", pagePath+"?request=b", "", "")
		if w.Code != 200 || w.Header().Get("Content-Security-Policy") != todayCSP || strings.Contains(w.Body.String(), "Sign in with") {
			t.Fatal(w.Code, w.Header(), w.Body)
		}
	})
}

func TestUnitCheckProviders(t *testing.T) {
	adapter := func(routes ...Route) Adapter { return &fakeAdapter{routes: routes, src: &source{}} }
	for _, tc := range []struct {
		name string
		as   []Adapter
		ok   bool
	}{
		{"none", nil, true},
		{"ui_callback", []Adapter{adapter(Route{"POST", "/ui/api/v1/auth/saml/loginResponse/{name}"})}, true},
		{"oauth_path", []Adapter{adapter(Route{"GET", oauthCallback})}, true},
		{"google_auth_path", []Adapter{adapter(Route{"GET", "/artifactory/api/auth/oauth2/loginResponse"})}, false},
		{"saml_legacy_acs", []Adapter{adapter(Route{"POST", samlACSLegacy})}, true},
		{"outside_ui", []Adapter{adapter(Route{"GET", "/artifactory/api/saml/loginResponse"})}, false},
		{"root", []Adapter{adapter(Route{"GET", "/"})}, false},
		{"prefix_trick", []Adapter{adapter(Route{"GET", "/uix/callback"})}, false},
		{"declared_twice", []Adapter{adapter(Route{"GET", testCallback}), adapter(Route{"GET", testCallback})}, false},
		{"same_pattern_other_method", []Adapter{adapter(Route{"GET", testCallback}), adapter(Route{"POST", testCallback})}, true},
		{"wildcard", []Adapter{adapter(Route{"GET", "/ui/sso/*"})}, false},
		{"regexp", []Adapter{adapter(Route{"GET", "/ui/sso/{name:[a-z]+}"})}, false},
		{"partial_param", []Adapter{adapter(Route{"GET", "/ui/sso/x{name}"})}, false},
		{"empty_param", []Adapter{adapter(Route{"GET", "/ui/sso/{}"})}, false},
		{"double_slash", []Adapter{adapter(Route{"GET", "/ui//sso"})}, false},
		{"method", []Adapter{adapter(Route{"PUT", testCallback})}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckAdapters(tc.as)
			if (err == nil) != tc.ok || (err != nil && !errors.Is(err, ErrAdapters)) {
				t.Fatal(err)
			}
			h := Handler{Service: &fakeLogin{}, Origin: testOrigin, Adapters: tc.as}
			if h.Enabled() != tc.ok {
				t.Fatal("Enabled ignores CheckAdapters")
			}
		})
	}
	dup1, dup2 := saml("dup"), saml("dup")
	crowd := &fakeProvider{ref: accessapi.ExternalProvider{Kind: accessapi.ExternalCrowd, Name: "crowd"}}
	oauth := &fakeProvider{ref: accessapi.ExternalProvider{Kind: accessapi.ExternalOAuth, Name: "gh"}}
	httpsso := &fakeProvider{ref: accessapi.ExternalProvider{Kind: accessapi.ExternalHTTPSSO, Name: "proxy"}}
	ldap := &fakeProvider{ref: accessapi.ExternalProvider{Kind: "ldap", Name: "corp"}}
	off := saml("off")
	off.off = true
	src := &source{}
	src.set(dup1, crowd, httpsso, dup2, ldap, off, oauth, saml("ok"))
	var got []string
	for _, p := range usable(t.Context(), src.list) {
		got = append(got, p.Ref().String())
	}
	if strings.Join(got, ",") != "crowd:crowd,oauth:gh,saml:ok" {
		t.Fatal(got)
	}
	if usable(t.Context(), nil) != nil {
		t.Fatal("nil source")
	}
}

func TestUnitRegisteredProviders(t *testing.T) {
	corp := &revalidating{fakeProvider: saml("corp")}
	out := &signingOut{fakeProvider: saml("out")}
	plain := saml("plain")
	plain.logout = "https://elsewhere.example/logout"
	src := &source{}
	src.set(corp, out, plain)
	g := Registered{Source: src.list}
	ctx := t.Context()
	if got := g.LogoutURL(ctx, accessapi.SSOSession{Provider: corp.ref}); got != idpOrigin+"/logout" {
		t.Fatal("logout", got)
	}
	if got := g.LogoutURL(ctx, accessapi.SSOSession{Provider: plain.ref}); got != "" {
		t.Fatal("logout outside Origins", got)
	}
	unknown := accessapi.ExternalProvider{Kind: accessapi.ExternalSAML, Name: "gone"}
	if got := g.LogoutURL(ctx, accessapi.SSOSession{Provider: unknown}); got != "" {
		t.Fatal(got)
	}
	plain.logout = ""
	if got := g.LogoutURL(ctx, accessapi.SSOSession{Provider: plain.ref}); got != "" {
		t.Fatal(got)
	}
	s := accessapi.SSOSession{Provider: corp.ref, User: "alice", ProviderState: "first"}
	if got, err := g.Revalidate(ctx, s); err != nil || got.ProviderState != "revalidated" || corp.calls != 1 {
		t.Fatal(got, err, corp.calls)
	}
	corp.err = errIdP
	if _, err := g.Revalidate(ctx, s); !errors.Is(err, errIdP) {
		t.Fatal(err)
	}
	s.Provider = plain.ref
	if got, err := g.Revalidate(ctx, s); err != nil || got != s {
		t.Fatal("provider without Revalidator changed the session", got, err)
	}
	s.Provider = unknown
	if _, err := g.Revalidate(ctx, s); !errors.Is(err, errUnknownProvider) {
		t.Fatal("unknown provider revalidated", err)
	}
	if err := g.SignOut(ctx, s); err != nil {
		t.Fatal(err)
	}
	s.Provider = plain.ref
	if err := g.SignOut(ctx, s); err != nil {
		t.Fatal(err)
	}
	s.Provider = out.ref
	if err := g.SignOut(ctx, s); err != nil || out.calls != 1 {
		t.Fatal(err, out.calls)
	}
	out.err = errIdP
	if err := g.SignOut(ctx, s); !errors.Is(err, errIdP) || out.calls != 2 {
		t.Fatal(err, out.calls)
	}
}

func TestUnitRunTimeProviders(t *testing.T) {
	f := &fakeLogin{page: accessapi.NativePage{Session: "cookie", CSRF: "csrf", Client: "npm", Browser: "b"}}
	h, src, ad := ssoHandler(f)
	router := chi.NewRouter()
	h.Mount(router)
	serve := func(r chi.Router, method, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), method, path, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	if w := serve(router, "GET", pagePath+"?request=b"); strings.Contains(w.Body.String(), "Sign in with") {
		t.Fatal("provider listed before it exists")
	}
	late := saml("late")
	src.set(late)
	if w := serve(router, "GET", pagePath+"?request=b"); !strings.Contains(w.Body.String(), "Sign in with Corp late") {
		t.Fatal("provider created after Mount not listed", w.Body)
	}
	if w := serve(router, "GET", "/ui/native-login/sso/test/late?state=s"); w.Code != 303 || f.completed != "s/alice" {
		t.Fatal("callback of a late provider", w.Code, f.completed)
	}
	g := Registered{Source: src.list}
	session := accessapi.SSOSession{Provider: late.ref, User: "alice"}
	if _, err := g.Revalidate(t.Context(), session); err != nil {
		t.Fatal(err)
	}
	src.set()
	if w := serve(router, "GET", pagePath+"?request=b"); strings.Contains(w.Body.String(), "Sign in with") {
		t.Fatal("deleted provider still listed")
	}
	if w := serve(router, "GET", "/ui/native-login/sso/test/late?state=s"); w.Code != 401 {
		t.Fatal("deleted provider's callback completed", w.Code)
	}
	if _, err := g.Revalidate(t.Context(), session); err == nil {
		t.Fatal("deleted provider's session revalidated")
	}

	// One adapter, two routers: each serves its callbacks, and a second
	// Mount on one router registers nothing again.
	src.set(late)
	second := chi.NewRouter()
	h.Mount(second)
	h.Mount(second)
	for _, r := range []chi.Router{router, second} {
		if w := serve(r, "GET", "/ui/native-login/sso/test/late?state=s"); w.Code != 303 {
			t.Fatal("router without the callback", w.Code)
		}
		count := 0
		if err := chi.Walk(r, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
			if method == http.MethodGet && route == testCallback {
				count++
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		ad.mu.Lock()
		mounted := ad.mounted[r]
		ad.mu.Unlock()
		if count != 1 || mounted != 1 {
			t.Fatal("callback registrations", count, mounted)
		}
	}
}

// autoRedirecting is a provider whose AutoRedirect a test sets.
type autoRedirecting struct {
	*fakeProvider
	auto bool
}

func (p *autoRedirecting) AutoRedirect(context.Context) bool { return p.auto }

// TestUnitNativeLoginSSOAutoRedirect: a sign-in page whose only usable
// provider asks to auto-redirect sends the browser straight to it, with the
// browser and state cookies a chosen sign-in sets. With the flag off, a
// second usable provider, a provider that cannot ask, a signed-in or an
// approved page, or a redirect outside the provider's origins, the page is
// what it was.
func TestUnitNativeLoginSSOAutoRedirect(t *testing.T) {
	f := &fakeLogin{page: accessapi.NativePage{Session: "cookie", CSRF: "csrf", Client: "npm", Browser: "b"}}
	corp := &autoRedirecting{fakeProvider: saml("corp"), auto: true}
	h, src, _ := ssoHandler(f, corp)
	w := request(t, h, "GET", pagePath+"?request=b", "", "")
	if w.Code != 303 || w.Header().Get("Location") != idpOrigin+"/authorize?state=state" {
		t.Fatal("auto-redirect", w.Code, w.Header(), w.Body)
	}
	if c := cookieNamed(w, stateCookieName); c == nil || c.Value != "state-cookie" || c.SameSite != http.SameSiteLaxMode {
		t.Fatal("state cookie", c)
	}
	if c := cookieNamed(w, cookieName); c == nil || c.Value != "cookie" {
		t.Fatal("browser cookie", c)
	}
	if len(f.begun) != 1 || f.begun[0] != "saml:corp" {
		t.Fatal("begun", f.begun)
	}

	listed := func(t *testing.T, what string) {
		t.Helper()
		w := request(t, h, "GET", pagePath+"?request=b", "", "")
		if w.Code != 200 || w.Header().Get("Location") != "" {
			t.Fatal(what, w.Code, w.Header())
		}
	}
	corp.auto = false
	listed(t, "flag off")
	corp.auto = true
	other := &autoRedirecting{fakeProvider: &fakeProvider{
		ref: accessapi.ExternalProvider{Kind: accessapi.ExternalOAuth, Name: "gh"}, label: "GitHub", origins: []string{"https://github.example"},
	}, auto: true}
	src.set(corp, other)
	listed(t, "two providers")
	other.off = true
	if w := request(t, h, "GET", pagePath+"?request=b", "", ""); w.Code != 303 {
		t.Fatal("an unavailable second provider stopped the redirect", w.Code)
	}
	src.set(saml("plain"))
	listed(t, "a provider without AutoRedirect")
	src.set(corp)
	f.page.User = "alice"
	listed(t, "signed in")
	f.page.User, f.page.Approved = "", true
	listed(t, "approved")
	f.page.Approved = false
	corp.redirect = "https://evil.example/authorize"
	if w := request(t, h, "GET", pagePath+"?request=b", "", ""); w.Code != 400 || cookieNamed(w, stateCookieName) != nil {
		t.Fatal("redirect outside origins", w.Code, w.Header())
	}
}
