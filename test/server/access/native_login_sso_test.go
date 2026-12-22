package access_test

import (
	"bytes"
	"encoding/json"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	nativeloginhttp "github.com/weaveplatform/artifactweave/internal/access/adapters/http/login"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/access/core/token"
	appsql "github.com/weaveplatform/artifactweave/internal/app/adapters/sql"
	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
	"github.com/weaveplatform/artifactweave/internal/platform/crypt"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/dialect"
	"github.com/weaveplatform/artifactweave/internal/platform/sql/sqltest"
	"github.com/weaveplatform/artifactweave/test/server/support"
)

var nativeFormAction = regexp.MustCompile(`<form method="post" action="([^"]+)">`)

// ssoClock is the approval clock the router's access module reads.
type ssoClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *ssoClock) Now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *ssoClock) add(d time.Duration) { c.mu.Lock(); c.now = c.now.Add(d); c.mu.Unlock() }

// ssoWorld is a SQL-backed router with one model SAML provider.
type ssoWorld struct {
	t      *testing.T
	h      http.Handler
	db     *appsql.Store
	tokens *token.Service
	clock  *ssoClock
	fed    *accesstest.SignInProviders
	corp   *accesstest.SignInProvider
}

func nativeSSOWorld(t *testing.T, db *appsql.Store, tune ...func(*authn.Options)) *ssoWorld {
	t.Helper()
	ctx := t.Context()
	support.Seed(t, db)
	if err := db.Instance().Init(ctx, instance.InstanceIdentity{InstanceID: "jfrt@01234567-89ab-4cde-8f01-23456789abcd", ProtocolVersion: 1}); err != nil {
		t.Fatal(err)
	}
	for _, u := range []accesstest.User{
		{Name: "sso-user", Realm: "saml", Groups: []string{"readers"}},
		{Name: "ui-off", Realm: "saml", Groups: []string{"readers"}, DisableUIAccess: true},
		{Name: "off-user", Realm: "saml", Groups: []string{"readers"}, Status: accesstest.UserDisabled},
		{Name: "proxy-user", Realm: "http-sso", Groups: []string{"readers"}},
	} {
		if err := db.Users().Create(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Repos().Create(ctx, *repo.Defaults(&repo.Config{Key: "npm-login", Class: repo.Local, PackageType: repo.NPM})); err != nil {
		t.Fatal(err)
	}
	tokens, err := token.New(ctx, db, token.Options{KeyBits: 1024})
	if err != nil {
		t.Fatal(err)
	}
	fed := accesstest.NewSignInProviders(t, db)
	opts := authn.Options{
		Hash: testHash, Tokens: tokens, APIRestrictions: db.APIRestrictions(),
		External: fed.External(), Tx: db, Guard: db.Projects().Guard, Groups: db.Groups(),
	}
	for _, f := range tune {
		f(&opts)
	}
	a, err := authn.NewAuthenticator(db.Users(), db.Settings(), opts)
	if err != nil {
		t.Fatal(err)
	}
	blobs, err := fs.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(config.LoadOptions{Flags: map[string]string{
		"native_login.enabled": "true", "native_login.origin": nativeOrigin,
		"native_login.session_idle": "30m", "native_login.session_lifetime": "8h",
	}})
	if err != nil {
		t.Fatal(err)
	}
	w := &ssoWorld{t: t, db: db, tokens: tokens, clock: &ssoClock{now: time.Now()}, fed: fed}
	w.corp = fed.Add(t, "saml", "corp", nativeOrigin)
	settings := cfg.Access()
	w.h = New(Config{
		Store: db, Blobs: blobs, Auth: a, Tokens: tokens, PasswordHash: testHash,
		NativeLoginEnabled: settings.NativeLoginEnabled, NativeLoginOrigin: settings.NativeLoginOrigin,
		NativeLoginSessionIdle: settings.NativeLoginSessionIdle, NativeLoginSessionLifetime: settings.NativeLoginSessionLifetime,
		NPMLoginTokenExpiry: settings.NativeLoginTokenExpiry, NativeLoginNow: w.clock.Now,
		External: fed.Publisher(a), SignInProviders: fed.Source(), SignInAdapters: []nativeloginhttp.Adapter{fed.Adapter()},
	})
	return w
}

// ssoBrowser is one browser tab: its cookies, scoped by path as a browser
// scopes them, and the approval form it was last shown.
type ssoBrowser struct {
	t          *testing.T
	h          http.Handler
	page, poll string
	jar        map[string]*http.Cookie
	csrf       string
	action     string
	// state is the last IdP redirect's state, and complete the completion
	// URL the last callback answered.
	state, callback, complete string
}

func (w *ssoWorld) npm() *ssoBrowser {
	nb := newNativeBrowser(w.t, w.h)
	return &ssoBrowser{t: w.t, h: w.h, page: nb.page, poll: nb.poll, jar: map[string]*http.Cookie{}}
}

func (b *ssoBrowser) do(method, target, body string, headers map[string]string) *httptest.ResponseRecorder {
	b.t.Helper()
	r := httptest.NewRequestWithContext(b.t.Context(), method, target, strings.NewReader(body))
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	for _, c := range b.jar {
		if strings.HasPrefix(r.URL.Path, c.Path) {
			r.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
		}
	}
	w := httptest.NewRecorder()
	b.h.ServeHTTP(w, r)
	for _, c := range w.Result().Cookies() {
		if c.MaxAge < 0 {
			delete(b.jar, c.Name)
			continue
		}
		b.jar[c.Name] = c
	}
	if m := nativeCSRF.FindStringSubmatch(w.Body.String()); len(m) == 2 {
		b.csrf = m[1]
	}
	if m := nativeFormAction.FindStringSubmatch(w.Body.String()); len(m) == 2 {
		b.action = html.UnescapeString(m[1])
	}
	return w
}

func (b *ssoBrowser) open() *httptest.ResponseRecorder {
	b.t.Helper()
	w := b.do(http.MethodGet, b.page, "", nil)
	if w.Code != 200 {
		b.t.Fatal("open", w.Code, w.Body)
	}
	return w
}

func (b *ssoBrowser) post(target string, form url.Values) *httptest.ResponseRecorder {
	b.t.Helper()
	form.Set("csrf", b.csrf)
	return b.do(http.MethodPost, target, form.Encode(), map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Origin": nativeOrigin})
}

// choose posts action=sso for p and follows the model IdP back to the
// callback, returning the callback's answer.
func (b *ssoBrowser) choose(p *accesstest.SignInProvider) *httptest.ResponseRecorder {
	b.t.Helper()
	w := b.post(b.page, url.Values{"action": {"sso"}, "provider": {p.Ref().String()}})
	if w.Code != http.StatusSeeOther || !strings.HasPrefix(w.Header().Get("Location"), p.IdPURL()+"/") {
		b.t.Fatal("sign-in choice", w.Code, w.Header(), w.Body)
	}
	idp, err := url.Parse(w.Header().Get("Location"))
	if err != nil {
		b.t.Fatal(err)
	}
	b.state = idp.Query().Get("state")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(b.t.Context(), http.MethodGet, idp.String(), nil)
	if err != nil {
		b.t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	_ = resp.Body.Close()
	b.callback = resp.Header.Get("Location")
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(b.callback, nativeOrigin+"/ui/native-login/sso/test/") {
		b.t.Fatal("model IdP", resp.StatusCode, b.callback)
	}
	// The IdP's answer arrives by a cross-site navigation, which a Strict
	// cookie does not ride on: the callback relies on none.
	cb := b.do(http.MethodGet, b.callback, "", nil)
	b.complete = cb.Header().Get("Location")
	return cb
}

// finish loads the completion page the callback sent the browser to.
func (b *ssoBrowser) finish() *httptest.ResponseRecorder {
	b.t.Helper()
	return b.do(http.MethodGet, b.complete, "", nil)
}

// signIn runs a whole external sign-in through p and returns the consent
// page the completion response itself renders.
func (b *ssoBrowser) signIn(p *accesstest.SignInProvider) *httptest.ResponseRecorder {
	b.t.Helper()
	b.open()
	if cb := b.choose(p); cb.Code != http.StatusSeeOther || !strings.HasPrefix(b.complete, nativeOrigin+"/ui/native-login/sso/complete?c=") {
		b.t.Fatal("callback", cb.Code, cb.Header(), cb.Body)
	}
	w := b.finish()
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Signed in as sso-user via Model "+p.Ref().Name) {
		b.t.Fatal("completion", w.Code, w.Body)
	}
	if !strings.HasPrefix(b.action, "/ui/native-login?request=") || b.jar["aw_sso_session"] == nil || b.jar["aw_sso_state"] != nil {
		b.t.Fatal("completion page", b.action, b.jar)
	}
	return w
}

// approve posts approve from the last form shown, to the URL it names.
func (b *ssoBrowser) approve() *httptest.ResponseRecorder {
	b.t.Helper()
	return b.post(b.action, url.Values{"action": {"approve"}})
}

// redeem polls npm once and returns the token, or "".
func (b *ssoBrowser) redeem() (int, string) {
	b.t.Helper()
	w := b.do(http.MethodGet, b.poll, "", nil)
	var out struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out.Token
}

// tab is a second browser tab sharing this browser's SSO session cookie.
func (w *ssoWorld) tab(of *ssoBrowser) *ssoBrowser {
	b := w.npm()
	if c := of.jar["aw_sso_session"]; c != nil {
		b.jar["aw_sso_session"] = c
	}
	return b
}

// actsAs checks a token acts with the user's current permissions and is
// revocable.
func (w *ssoWorld) actsAs(raw, user string) {
	t := w.t
	t.Helper()
	b := &ssoBrowser{t: t, h: w.h, jar: map[string]*http.Cookie{}}
	bearer := map[string]string{"Authorization": "Bearer " + raw}
	if rec := b.do(http.MethodGet, "/artifactory/api/npm/npm-login/-/whoami", "", bearer); rec.Code != 200 || !strings.Contains(rec.Body.String(), user) {
		t.Fatal("token unusable", rec.Code, rec.Body)
	}
	if rec := b.do(http.MethodPut, "/artifactory/npm-login/forbidden.txt", "x", bearer); rec.Code != http.StatusForbidden {
		t.Fatal("token broader than the user", rec.Code, rec.Body)
	}
	if err := w.tokens.RevokeValue(t.Context(), raw); err != nil {
		t.Fatal(err)
	}
	if rec := b.do(http.MethodGet, "/artifactory/api/npm/npm-login/-/whoami", "", bearer); rec.Code != http.StatusUnauthorized {
		t.Fatal("revoked token accepted", rec.Code)
	}
}

func (w *ssoWorld) noTokens() {
	w.t.Helper()
	stored, _, err := w.db.Tokens().List(w.t.Context(), accesstest.TokenFilter{}, kernel.Page{Limit: 10})
	if err != nil || len(stored) != 0 {
		w.t.Fatal("token issued", len(stored), err)
	}
}

func TestAccNativeLoginSSOSQL(t *testing.T) {
	keys, err := crypt.New(bytes.Repeat([]byte{8}, 32))
	if err != nil {
		t.Fatal(err)
	}
	sqltest.RunModule(
		t,
		appsql.Modules(),
		func(s *dialect.Store) *appsql.Store { return appsql.New(s.DB(), s.Dialect(), keys) },
		func(t *testing.T, newStore func(*testing.T) *appsql.Store) {
			t.Run("npm_through_provider", func(t *testing.T) {
				w := nativeSSOWorld(t, newStore(t))
				b := w.npm()
				page := b.open()
				if !strings.Contains(page.Body.String(), "Sign in with Model corp") || !strings.Contains(page.Body.String(), `name="password"`) {
					t.Fatal("sign-in choices", page.Body)
				}
				b.signIn(w.corp)
				if rec := b.approve(); rec.Code != 200 {
					t.Fatal("consent", rec.Code, rec.Body)
				}
				code, raw := b.redeem()
				if code != 200 || raw == "" {
					t.Fatal("redeem", code)
				}
				w.actsAs(raw, "sso-user")
			})
			t.Run("terraform_through_provider", func(t *testing.T) {
				w := nativeSSOWorld(t, newStore(t))
				b := &ssoBrowser{t: t, h: w.h, jar: map[string]*http.Cookie{}}
				query := url.Values{
					"response_type": {"code"}, "client_id": {"terraform-cli"}, "redirect_uri": {"http://localhost:10000/login"},
					"state": {"bound state"}, "code_challenge": {"E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"}, "code_challenge_method": {"S256"},
				}
				rec := b.do(http.MethodGet, "/ui/terraform/oauth2/authorize?"+query.Encode(), "", nil)
				if rec.Code != 303 {
					t.Fatal(rec.Code, rec.Body)
				}
				b.page = rec.Header().Get("Location")
				b.signIn(w.corp)
				rec = b.approve()
				callback, err := url.Parse(rec.Header().Get("Location"))
				if rec.Code != 303 || err != nil || callback.Host != "localhost:10000" || callback.Query().Get("code") == "" {
					t.Fatal("callback", rec.Code, callback, err)
				}
				exchange := url.Values{
					"grant_type": {"authorization_code"}, "client_id": {"terraform-cli"}, "redirect_uri": {"http://localhost:10000/login"},
					"code": {callback.Query().Get("code")}, "code_verifier": {"dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"},
				}
				rec = b.do(http.MethodPost, "/artifactory/api/oauth2/token", exchange.Encode(), map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
				var out map[string]any
				if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil || out["access_token"] == nil {
					t.Fatal(rec.Code, rec.Body)
				}
				raw, _ := out["access_token"].(string)
				w.actsAs(raw, "sso-user")
			})
			t.Run("second_approval_without_idp", func(t *testing.T) {
				w := nativeSSOWorld(t, newStore(t))
				first := w.npm()
				first.signIn(w.corp)
				if rec := first.approve(); rec.Code != 200 {
					t.Fatal(rec.Code)
				}
				hits, _, _ := w.corp.Counts()
				second := w.tab(first)
				page := second.open()
				if !strings.Contains(page.Body.String(), "Signed in as sso-user via Model corp") {
					t.Fatal("session not adopted", page.Body)
				}
				if rec := second.approve(); rec.Code != 200 {
					t.Fatal("consent", rec.Code, rec.Body)
				}
				if code, raw := second.redeem(); code != 200 || raw == "" {
					t.Fatal("second token", code)
				}
				if after, _, _ := w.corp.Counts(); after != hits {
					t.Fatal("IdP contacted again", hits, after)
				}
				// Past the idle lifetime the page asks for sign-in again.
				w.clock.add(30 * time.Minute)
				if page := w.tab(first).open(); strings.Contains(page.Body.String(), "Signed in as") || !strings.Contains(page.Body.String(), "Sign in with") {
					t.Fatal("idle session adopted", page.Body)
				}
			})
			t.Run("provider_changed", func(t *testing.T) {
				w := nativeSSOWorld(t, newStore(t))
				b := w.npm()
				b.signIn(w.corp)
				w.corp.SetRevision("2")
				if rec := b.approve(); rec.Code != 400 {
					t.Fatal("consent after a provider change", rec.Code, rec.Body)
				}
				page := b.open()
				if body := page.Body.String(); !strings.Contains(body, "Sign in with") || strings.Contains(body, "Signed in as") {
					t.Fatal("approval still bound", body)
				}
				if body := w.tab(b).open().Body.String(); !strings.Contains(body, "Sign in with") || strings.Contains(body, "Signed in as") {
					t.Fatal("ended session adopted", body)
				}
				w.noTokens()
			})
			// XR-13 (owner decision 23): an approval already approved is not
			// dropped when its provider's settings change; redemption rechecks
			// the user against the provider's current revision and fails.
			t.Run("approved_then_provider_changed", func(t *testing.T) {
				w := nativeSSOWorld(t, newStore(t))
				b := w.npm()
				b.signIn(w.corp)
				if rec := b.approve(); rec.Code != 200 {
					t.Fatal("consent", rec.Code, rec.Body)
				}
				w.corp.SetRevision("2")
				if code, raw := b.redeem(); code == 200 || raw != "" {
					t.Fatal("redeemed after a provider change", code)
				}
				if code, raw := b.redeem(); code == 200 || raw != "" {
					t.Fatal("redeemed on retry after a provider change", code)
				}
				w.noTokens()
			})
			t.Run("logout", func(t *testing.T) {
				w := nativeSSOWorld(t, newStore(t))
				w.corp.SetSignOuter(true)
				a := w.npm()
				a.signIn(w.corp)
				issued := w.tab(a)
				issued.open()
				if rec := issued.approve(); rec.Code != 200 {
					t.Fatal(rec.Code)
				}
				_, raw := issued.redeem()
				pending := w.tab(a)
				if body := pending.open().Body.String(); !strings.Contains(body, "Signed in as") {
					t.Fatal("second approval not bound", body)
				}
				rec := a.post(a.action, url.Values{"action": {"logout"}})
				if rec.Code != 303 || rec.Header().Get("Location") != w.corp.LogoutURL() || a.jar["aw_sso_session"] != nil {
					t.Fatal("sign-out", rec.Code, rec.Header())
				}
				for _, x := range []*ssoBrowser{a, pending} {
					if rec := x.do(http.MethodGet, x.page, "", nil); rec.Code != 400 {
						t.Fatal("bound approval survived sign-out", rec.Code)
					}
				}
				if _, _, signOuts := w.corp.Counts(); signOuts != 1 {
					t.Fatal("provider sign-outs", signOuts)
				}
				bearer := map[string]string{"Authorization": "Bearer " + raw}
				if rec := a.do(http.MethodGet, "/artifactory/api/npm/npm-login/-/whoami", "", bearer); rec.Code != 200 {
					t.Fatal("sign-out revoked an issued token", rec.Code)
				}
			})
			t.Run("refusals", func(t *testing.T) {
				for _, tc := range []struct {
					name, user string
					transient  bool
					// atCallback marks a refusal publication itself makes.
					atCallback bool
				}{
					{"disable_ui_access", "ui-off", false, false},
					{"disabled", "off-user", false, true},
					{"transient", "nobody", true, false},
					{"unlisted_realm", "proxy-user", false, false},
				} {
					t.Run(tc.name, func(t *testing.T) {
						w := nativeSSOWorld(t, newStore(t))
						w.corp.SetUser(tc.user)
						w.corp.SetAutoCreate(!tc.transient)
						b := w.npm()
						b.open()
						cb := b.choose(w.corp)
						if tc.atCallback {
							if cb.Code != 400 || b.complete != "" {
								t.Fatal("refused at publication", cb.Code, cb.Header())
							}
						} else {
							if cb.Code != 303 {
								t.Fatal("callback", cb.Code, cb.Body)
							}
							rec := b.finish()
							if rec.Code != 400 || b.jar["aw_sso_session"] != nil {
								t.Fatal("refused at finish", rec.Code, rec.Body)
							}
							if msg := strings.Contains(rec.Body.String(), "ask an administrator to create it"); msg != tc.transient {
								t.Fatal("transient message", rec.Body)
							}
						}
						if code, _ := b.redeem(); code != 202 {
							t.Fatal("approval advanced", code)
						}
						w.noTokens()
					})
				}
			})
			t.Run("replays", func(t *testing.T) {
				for _, tc := range []struct {
					name string
					run  func(w *ssoWorld, b *ssoBrowser) *httptest.ResponseRecorder
				}{
					{"state_twice", func(w *ssoWorld, b *ssoBrowser) *httptest.ResponseRecorder {
						b.choose(w.corp)
						return b.do(http.MethodGet, b.callback, "", nil)
					}},
					{"completion_twice", func(w *ssoWorld, b *ssoBrowser) *httptest.ResponseRecorder {
						b.choose(w.corp)
						state := b.jar["aw_sso_state"]
						if rec := b.finish(); rec.Code != 200 {
							b.t.Fatal(rec.Code)
						}
						b.jar["aw_sso_state"] = state
						return b.finish()
					}},
					{"pending_expired", func(w *ssoWorld, b *ssoBrowser) *httptest.ResponseRecorder {
						rec := b.post(b.page, url.Values{"action": {"sso"}, "provider": {w.corp.Ref().String()}})
						idp, err := url.Parse(rec.Header().Get("Location"))
						if rec.Code != 303 || err != nil {
							b.t.Fatal(rec.Code, err)
						}
						w.clock.add(5 * time.Minute)
						return b.do(http.MethodGet, nativeOrigin+"/ui/native-login/sso/test/corp?state="+url.QueryEscape(idp.Query().Get("state")), "", nil)
					}},
					{"completion_expired", func(w *ssoWorld, b *ssoBrowser) *httptest.ResponseRecorder {
						b.choose(w.corp)
						w.clock.add(time.Minute)
						return b.finish()
					}},
					{"other_provider", func(w *ssoWorld, b *ssoBrowser) *httptest.ResponseRecorder {
						w.fed.Add(b.t, "oauth", "other", nativeOrigin)
						rec := b.post(b.page, url.Values{"action": {"sso"}, "provider": {w.corp.Ref().String()}})
						idp, err := url.Parse(rec.Header().Get("Location"))
						if rec.Code != 303 || err != nil {
							b.t.Fatal(rec.Code, err)
						}
						// The other provider's callback carries corp's state.
						return b.do(http.MethodGet, nativeOrigin+"/ui/native-login/sso/test/other?state="+url.QueryEscape(idp.Query().Get("state")), "", nil)
					}},
					{"no_state_cookie", func(w *ssoWorld, b *ssoBrowser) *httptest.ResponseRecorder {
						b.choose(w.corp)
						delete(b.jar, "aw_sso_state")
						return b.finish()
					}},
				} {
					t.Run(tc.name, func(t *testing.T) {
						w := nativeSSOWorld(t, newStore(t))
						b := w.npm()
						b.open()
						if rec := tc.run(w, b); rec.Code != 400 {
							t.Fatal("replay accepted", rec.Code, rec.Header(), rec.Body)
						}
						if b.jar["aw_sso_session"] != nil && tc.name != "completion_twice" {
							t.Fatal("session started")
						}
						if code, _ := b.redeem(); code != 202 && tc.name != "completion_twice" && tc.name != "pending_expired" {
							t.Fatal("approval advanced", code)
						}
						w.noTokens()
					})
				}
			})
		},
		sqltest.WithPostgres(),
		sqltest.WithKeyring(keys),
	)
}
