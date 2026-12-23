package access_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	nativeloginhttp "github.com/weaveplatform/artifactweave/internal/access/adapters/http/login"
	"github.com/weaveplatform/artifactweave/internal/access/adapters/oidcidp"
	"github.com/weaveplatform/artifactweave/internal/app"
	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
	"github.com/weaveplatform/artifactweave/pkg/containertest"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

const (
	// oauthRealm is model.RealmOAuth, the realm a published OAuth user
	// carries, which test code outside access may not import.
	oauthRealm       = "oauth"
	oauthLoginClient = "artifactweave"
	oauthLoginSecret = "oauth-login-client-secret-fixture"
)

var oauthBackends = []string{"sqlite", "postgres"}

// oauthIdP is a fixture's browser step: it follows an authorization URL and
// returns the redirect back to this server's callback.
type oauthIdP func(ctx context.Context, client *http.Client, authorize string) (*url.URL, error)

// oauthLoginWorld is a runtime on one backend with native login on, a
// router built over the runtime's OAuth sign-in as serve builds it, and a
// browser client that trusts the fixtures' CAs, which the runtime's OAuth
// client trusts too (RuntimeOptions.OAuthRootCAs).
type oauthLoginWorld struct {
	baselineWorld
	backend string
	config  config.Config
	opts    app.RuntimeOptions
	rt      *harness.Runtime
	idp     *http.Client
	roots   *x509.CertPool
}

func newOAuthLoginWorld(t *testing.T, backend string, cas ...[]byte) *oauthLoginWorld {
	t.Helper()
	roots := x509.NewCertPool()
	for _, ca := range cas {
		if !roots.AppendCertsFromPEM(ca) {
			t.Fatal("no CA in PEM")
		}
	}
	cfg := ldapWorldConfig(t, backend)
	cfg.NativeLogin.Enabled, cfg.NativeLogin.Origin = true, nativeOrigin
	opts := harness.AppOptions()
	opts.OAuthRootCAs = roots
	rt := harness.OpenApp(t, cfg, opts)
	t.Cleanup(func() { _ = rt.Close(context.Background()) })
	w := &oauthLoginWorld{
		backend: backend, config: cfg, opts: opts, rt: rt, roots: roots,
		idp: &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}}},
	}
	w.t, w.h = t, oauthLoginRouter(rt, rt.SignIn)
	if err := rt.Store.Repos().Create(t.Context(), *repo.Defaults(&repo.Config{Key: "npm-login", Class: repo.Local, PackageType: repo.NPM})); err != nil {
		t.Fatal(err)
	}
	admin := basic("admin", "pw")
	ldapCall(t, w.h, http.MethodPut, accessLockPath, admin, `{"clientLoginSuspensionEnabled":false}`, http.StatusOK)
	ldapCall(t, w.h, http.MethodPut, secUsers+"/dev", admin, `{"name":"dev","email":"dev@example.com","password":"`+devPassword+`"}`, http.StatusCreated)
	ldapCall(t, w.h, http.MethodPut, "/artifactory/api/security/groups/devs", admin, `{"name":"devs"}`, http.StatusCreated)
	var issued struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal([]byte(ldapCall(t, w.h, http.MethodPost, "/access/api/v1/tokens", admin,
		`{"scope":"applied-permissions/admin"}`, http.StatusOK)), &issued); err != nil || issued.AccessToken == "" {
		t.Fatalf("admin token: %v %+v", err, issued)
	}
	w.admin = bearerAuth(issued.AccessToken)
	return w
}

// oauthLoginRouter is the router over rt with native login on and the
// given provider source in front of the runtime's callbacks.
func oauthLoginRouter(rt *harness.Runtime, providers nativeloginhttp.Source) http.Handler {
	return harness.Router(harness.Config{
		Store: rt.Store, Auth: rt.Auth, Tokens: rt.Tokens, Blobs: rt.Blobs, Keys: rt.Keys, LDAP: rt.LDAP,
		AllowBasicAuthTokens: true, Logger: slog.New(slog.DiscardHandler),
		NativeLoginEnabled: true, NativeLoginOrigin: nativeOrigin,
		External: rt.External, SignInProviders: providers, SignInAdapters: rt.SignInAdapters,
	})
}

// oauthSpec is one provider as the descriptor's oauthProvidersSettings
// writes it.
type oauthSpec map[string]any

// issuerSpec is an openId provider at the in-process issuer p, which
// registers this server's callback for it.
func issuerSpec(p *accesstest.OIDCProvider) oauthSpec {
	p.Client(oauthLoginClient, oauthLoginSecret, nativeOrigin+oidcidp.CallbackPath)
	return oauthSpec{
		"enabled": true, "providerType": "openId", "id": oauthLoginClient, "secret": oauthLoginSecret,
		"authUrl": p.URL() + "/authorize", "tokenUrl": p.URL() + "/token", "apiUrl": p.URL() + "/userinfo",
	}
}

// modelSpec is a provider of m's type at the model m.
func modelSpec(m *accesstest.OAuthProvider, domain string) oauthSpec {
	m.Client(oauthLoginClient, oauthLoginSecret)
	s := oauthSpec{
		"enabled": true, "providerType": string(m.Kind()), "id": oauthLoginClient, "secret": oauthLoginSecret,
		"authUrl": m.AuthURL(), "tokenUrl": m.TokenURL(), "apiUrl": m.APIURL(),
	}
	if domain != "" {
		s["domain"] = domain
	}
	return s
}

// configure writes the OAuth settings through the descriptor, as
// artifactory_oauth_settings does: the switches and the complete provider
// set.
func (w *oauthLoginWorld) configure(persist bool, providers map[string]oauthSpec) {
	w.t.Helper()
	w.configureSwitches(true, persist, providers)
}

func (w *oauthLoginWorld) configureSwitches(integration, persist bool, providers map[string]oauthSpec) {
	w.t.Helper()
	if providers == nil {
		providers = map[string]oauthSpec{}
	}
	doc, err := yaml.Marshal(map[string]any{"security": map[string]any{"oauthSettings": map[string]any{
		"enableIntegration": integration, "persistUsers": persist, "allowUserToAccessProfile": false,
		"oauthProvidersSettings": providers,
	}}})
	if err != nil {
		w.t.Fatal(err)
	}
	w.patch(string(doc), http.StatusOK)
}

// browser starts an npm web login and returns its browser tab.
func (w *oauthLoginWorld) browser() *ssoBrowser {
	w.t.Helper()
	nb := newNativeBrowser(w.t, w.h)
	return &ssoBrowser{t: w.t, h: w.h, page: nb.page, poll: nb.poll, jar: map[string]*http.Cookie{}}
}

// choose opens the approval page, chooses name and returns the IdP URL.
func (w *oauthLoginWorld) choose(b *ssoBrowser, name string) string {
	w.t.Helper()
	page := b.open()
	if !strings.Contains(page.Body.String(), "Sign in with "+name) {
		w.t.Fatalf("provider %s not offered: %s", name, page.Body)
	}
	rec := b.post(b.page, url.Values{"action": {"sso"}, "provider": {"oauth:" + name}})
	if rec.Code != http.StatusSeeOther {
		w.t.Fatalf("sign-in choice: %d %s", rec.Code, rec.Body)
	}
	return rec.Header().Get("Location")
}

// callback has the IdP answer authorize and sends its redirect to the
// callback, returning the callback's answer.
func (w *oauthLoginWorld) callback(b *ssoBrowser, idp oauthIdP, authorize string) *httptest.ResponseRecorder {
	w.t.Helper()
	back, err := idp(w.t.Context(), w.idp, authorize)
	if err != nil {
		w.t.Fatal(err)
	}
	if back.Scheme+"://"+back.Host != nativeOrigin {
		w.t.Fatalf("the IdP sent the browser to %s", back.Redacted())
	}
	b.callback = back.String()
	rec := b.do(http.MethodGet, b.callback, "", nil)
	b.complete = rec.Header().Get("Location")
	return rec
}

// signIn runs a whole sign-in through name and returns the consent page.
func (w *oauthLoginWorld) signIn(b *ssoBrowser, name, user string, idp oauthIdP) *httptest.ResponseRecorder {
	w.t.Helper()
	if cb := w.callback(b, idp, w.choose(b, name)); cb.Code != http.StatusSeeOther ||
		!strings.HasPrefix(b.complete, nativeOrigin+"/ui/native-login/sso/complete?c=") {
		w.t.Fatalf("callback: %d %v %s", cb.Code, cb.Header(), cb.Body)
	}
	page := b.finish()
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "Signed in as "+user+" via "+name) {
		w.t.Fatalf("completion: %d %s", page.Code, page.Body)
	}
	return page
}

// storedUser is what the tests read of a user, through the Access API.
type storedUser struct {
	Name   string   `json:"username"`
	Email  string   `json:"email"`
	Admin  bool     `json:"admin"`
	Realm  string   `json:"realm"`
	Groups []string `json:"groups"`
}

var errNoUser = errors.New("no such user")

// user reads name's stored user, or errNoUser.
func (w *oauthLoginWorld) user(name string) (storedUser, error) {
	w.t.Helper()
	rec := do(w.t, w.h, http.MethodGet, "/access/api/v2/users/"+url.PathEscape(name), w.admin, "")
	if rec.Code == http.StatusNotFound {
		return storedUser{}, errNoUser
	}
	var u storedUser
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &u) != nil {
		return storedUser{}, fmt.Errorf("read user %s: %d %s", name, rec.Code, rec.Body)
	}
	return u, nil
}

func (w *oauthLoginWorld) noUser(name string) {
	w.t.Helper()
	if u, err := w.user(name); !errors.Is(err, errNoUser) {
		w.t.Fatalf("user %s stored: %+v %v", name, u, err)
	}
}

func (w *oauthLoginWorld) externalEnabled() bool {
	w.t.Helper()
	on, err := w.rt.External.Enabled(w.t.Context())
	if err != nil {
		w.t.Fatal(err)
	}
	return on
}

// TestAccOAuthLoginSignIn signs a user in through each provider type and
// checks what is published: the OAuth realm, the username and email each
// type takes, no group change, and an identity named like an
// administrator refused. Each fixture records the redirect_uri it was sent.
func TestAccOAuthLoginSignIn(t *testing.T) {
	type flow struct {
		spec     func(t *testing.T) (oauthSpec, oauthIdP, []byte)
		user     string
		email    string
		redirect string
		queue    func(name string)
		recorded func() string
	}
	for _, kind := range []string{"openid-issuer", "openid-mock", "google", "github", "github-enterprise", "cloudfoundry"} {
		for _, backend := range oauthBackends {
			t.Run(kind+"/"+backend, func(t *testing.T) {
				var (
					spec     oauthSpec
					idp      oauthIdP
					ca       []byte
					queue    func(user string, admin bool)
					recorded func() string
					email    = "alice@example.com"
					redirect = nativeOrigin + oidcidp.CallbackPath
				)
				switch kind {
				case "openid-issuer":
					is := accesstest.StartIssuer(t)
					spec, idp, ca = issuerSpec(is.Primary), is.Primary.SignIn, is.Primary.CAPEM()
					queue = func(user string, _ bool) {
						is.Primary.Queue(accesstest.Identity{Subject: "sub-" + user, Claims: map[string]any{
							"preferred_username": user, "email": email, "email_verified": true, "groups": []string{"devs"},
						}})
					}
					recorded = func() string { r := is.Primary.Requests(); return r[len(r)-1].RedirectURI }
				case "openid-mock":
					ep := containertest.OAuth2Mock(t)
					iss := ep.Issuer("artifactweave")
					spec = oauthSpec{
						"enabled": true, "providerType": "openId", "id": oauthLoginClient, "secret": oauthLoginSecret,
						"authUrl": iss + "/authorize", "tokenUrl": iss + "/token", "apiUrl": iss + "/userinfo",
					}
					ca = ep.CAPEM
					var next string
					queue = func(user string, _ bool) { next = user }
					idp = func(ctx context.Context, c *http.Client, authorize string) (*url.URL, error) {
						return ep.SignIn(ctx, c, authorize, "sub-"+next, map[string]any{
							"preferred_username": next, "email": email, "email_verified": true, "groups": []string{"devs"},
						})
					}
					recorded = func() string { return redirect }
				default:
					var m *accesstest.OAuthProvider
					domain := ""
					switch kind {
					case "google":
						// Google shares the one 7.x callback (research 44,
						// XR-15), and its model redeems a code only under the
						// redirect_uri it was issued to.
						m, domain = accesstest.StartGoogle(t), "example.com"
					case "cloudfoundry":
						m = accesstest.StartUAA(t)
					default:
						m = accesstest.StartGitHub(t)
					}
					spec, idp, ca = modelSpec(m, domain), m.SignIn, m.CAPEM()
					queue = func(user string, _ bool) {
						m.Queue(accesstest.OAuthUser{Login: user, ID: int64(len(user)), Email: email, Domain: domain})
					}
					if kind == "google" {
						queue = func(user string, _ bool) {
							m.Queue(accesstest.OAuthUser{Login: user, ID: int64(len(user)), Email: user + "@example.com", Domain: domain})
						}
					}
					recorded = func() string {
						var last string
						for _, r := range m.Requests() {
							if r.Endpoint == "authorize" {
								last = r.RedirectURI
							}
						}
						return last
					}
				}
				w := newOAuthLoginWorld(t, backend, ca)
				w.configure(true, map[string]oauthSpec{"corp": spec})
				user, admin := "alice", "admin"
				if kind == "google" {
					user, admin, email = "alice@example.com", "admin@example.com", "alice@example.com"
				}
				queue("alice", false)
				w.signIn(w.browser(), "corp", user, idp)
				u, err := w.user(user)
				if err != nil {
					t.Fatal(err)
				}
				// The IdP's groups claim names devs; OAuth maps no groups, so
				// the user holds only readers, the group a new user joins.
				if u.Realm != oauthRealm || u.Email != email || slices.Contains(u.Groups, "devs") || !slices.Contains(u.Groups, "readers") {
					t.Fatalf("published user %+v", u)
				}
				if got := recorded(); got != redirect {
					t.Fatalf("redirect_uri %q, want %q", got, redirect)
				}
				if kind == "google" {
					// An administrator's name is no e-mail address, so the
					// refusal is proven for the types that take a login.
					return
				}
				before, err := w.user(admin)
				if err != nil {
					t.Fatal(err)
				}
				queue(admin, true)
				b := w.browser()
				if cb := w.callback(b, idp, w.choose(b, "corp")); cb.Code != http.StatusBadRequest {
					t.Fatalf("administrator-named identity: %d %s", cb.Code, cb.Body)
				}
				after, err := w.user(admin)
				if err != nil || after.Realm != before.Realm || !after.Admin || len(after.Groups) != len(before.Groups) {
					t.Fatalf("administrator changed: %+v %v", after, err)
				}
				// The administrator's own token still administers.
				ldapCall(t, w.h, http.MethodGet, secUsers, w.admin, "", http.StatusOK)
			})
		}
	}
}

// TestAccOAuthLoginCreatedAfterStart creates a provider through the API
// after the server started: the next approval page offers it, a sign-in
// publishes the user and makes ExternalIdentities.Enabled true, and once
// deleted it no longer counts and its callback refuses an earlier state.
func TestAccOAuthLoginCreatedAfterStart(t *testing.T) {
	for _, backend := range oauthBackends {
		t.Run(backend, func(t *testing.T) {
			is := accesstest.StartIssuer(t)
			w := newOAuthLoginWorld(t, backend, is.Primary.CAPEM())
			if page := w.browser().open(); strings.Contains(page.Body.String(), "Sign in with") || w.externalEnabled() {
				t.Fatalf("a provider before any was created: %s", page.Body)
			}
			w.configure(true, map[string]oauthSpec{"corp": issuerSpec(is.Primary)})
			is.Primary.Queue(accesstest.Identity{Subject: "s-1", Claims: map[string]any{"preferred_username": "carol"}})
			w.signIn(w.browser(), "corp", "carol", is.Primary.SignIn)
			if u, err := w.user("carol"); err != nil || u.Realm != oauthRealm {
				t.Fatalf("not published: %+v %v", u, err)
			}
			if !w.externalEnabled() {
				t.Fatal("ExternalIdentities.Enabled false with an enabled provider")
			}
			b := w.browser()
			authorize := w.choose(b, "corp")
			is.Primary.Queue(accesstest.Identity{Subject: "s-2", Claims: map[string]any{"preferred_username": "dave"}})
			w.configure(true, nil)
			if w.externalEnabled() {
				t.Fatal("a deleted provider still counts")
			}
			if cb := w.callback(b, is.Primary.SignIn, authorize); cb.Code != http.StatusUnauthorized {
				t.Fatalf("callback of a deleted provider: %d %s", cb.Code, cb.Body)
			}
			w.noUser("dave")
			if page := w.browser().open(); strings.Contains(page.Body.String(), "Sign in with") {
				t.Fatalf("deleted provider offered: %s", page.Body)
			}
		})
	}
}

// TestAccOAuthLoginNativeApproval approves npm web login and Terraform
// login.v1 through an OAuth session. Each gets a token that acts as the
// user and is refused once revoked; a reused callback, poll or code fails;
// with persistUsers off the transient user is refused with ID-03's message.
func TestAccOAuthLoginNativeApproval(t *testing.T) {
	for _, backend := range oauthBackends {
		t.Run(backend, func(t *testing.T) {
			is := accesstest.StartIssuer(t)
			w := newOAuthLoginWorld(t, backend, is.Primary.CAPEM())
			w.configure(true, map[string]oauthSpec{"corp": issuerSpec(is.Primary)})
			sso := &ssoWorld{t: t, h: w.h, db: w.rt.Store, tokens: w.rt.Tokens}

			is.Primary.Queue(accesstest.Identity{Subject: "s-1", Claims: map[string]any{"preferred_username": "erin"}})
			b := w.browser()
			w.signIn(b, "corp", "erin", is.Primary.SignIn)
			if rec := b.do(http.MethodGet, b.callback, "", nil); rec.Code != http.StatusUnauthorized {
				t.Fatalf("reused callback: %d %s", rec.Code, rec.Body)
			}
			if rec := b.approve(); rec.Code != http.StatusOK {
				t.Fatalf("consent: %d %s", rec.Code, rec.Body)
			}
			code, raw := b.redeem()
			if code != http.StatusOK || raw == "" {
				t.Fatalf("redeem: %d", code)
			}
			if again, _ := b.redeem(); again == http.StatusOK {
				t.Fatal("a poll redeemed twice")
			}
			sso.actsAs(raw, "erin")

			tf := &ssoBrowser{t: t, h: w.h, jar: map[string]*http.Cookie{}}
			query := url.Values{
				"response_type": {"code"}, "client_id": {"terraform-cli"}, "redirect_uri": {"http://localhost:10000/login"},
				"state": {"tf-state"}, "code_challenge": {"E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"}, "code_challenge_method": {"S256"},
			}
			rec := tf.do(http.MethodGet, "/ui/terraform/oauth2/authorize?"+query.Encode(), "", nil)
			if rec.Code != http.StatusSeeOther {
				t.Fatalf("authorize: %d %s", rec.Code, rec.Body)
			}
			tf.page = rec.Header().Get("Location")
			is.Primary.Queue(accesstest.Identity{Subject: "s-2", Claims: map[string]any{"preferred_username": "frank"}})
			w.signIn(tf, "corp", "frank", is.Primary.SignIn)
			rec = tf.approve()
			back, err := url.Parse(rec.Header().Get("Location"))
			if rec.Code != http.StatusSeeOther || err != nil || back.Query().Get("code") == "" {
				t.Fatalf("terraform consent: %d %v", rec.Code, err)
			}
			form := url.Values{
				"grant_type": {"authorization_code"}, "code": {back.Query().Get("code")}, "client_id": {"terraform-cli"},
				"redirect_uri": {"http://localhost:10000/login"}, "code_verifier": {"dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"},
			}
			exchange := func() *httptest.ResponseRecorder {
				return tf.do(http.MethodPost, "/artifactory/api/oauth2/token", form.Encode(), map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
			}
			rec = exchange()
			var tok struct {
				AccessToken string `json:"access_token"`
			}
			if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &tok) != nil || tok.AccessToken == "" {
				t.Fatalf("terraform exchange: %d %s", rec.Code, rec.Body)
			}
			if rec := exchange(); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid_grant") {
				t.Fatalf("reused code: %d %s", rec.Code, rec.Body)
			}
			sso.actsAs(tok.AccessToken, "frank")

			w.configure(false, map[string]oauthSpec{"corp": issuerSpec(is.Primary)})
			is.Primary.Queue(accesstest.Identity{Subject: "s-3", Claims: map[string]any{"preferred_username": "gina"}})
			tb := w.browser()
			if cb := w.callback(tb, is.Primary.SignIn, w.choose(tb, "corp")); cb.Code != http.StatusSeeOther {
				t.Fatalf("transient callback: %d %s", cb.Code, cb.Body)
			}
			page := tb.finish()
			if page.Code == http.StatusOK && strings.Contains(page.Body.String(), "Signed in as") {
				if rec := tb.approve(); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "not stored in artifactweave") {
					t.Fatalf("transient approval: %d %s", rec.Code, rec.Body)
				}
			} else if page.Code != http.StatusBadRequest || !strings.Contains(page.Body.String(), "not stored in artifactweave") {
				t.Fatalf("transient completion: %d %s", page.Code, page.Body)
			}
			w.noUser("gina")
		})
	}
}

// TestAccOAuthLoginRefusals refuses each faulty answer at the callback and
// publishes nothing: no user of the queued name exists afterwards.
func TestAccOAuthLoginRefusals(t *testing.T) {
	type refusal struct {
		name   string
		faults []accesstest.Fault
		claims map[string]any
		spec   func(s oauthSpec, is *accesstest.Issuer)
		before func(is *accesstest.Issuer)
		want   int
	}
	cases := []refusal{
		{name: "valid-control", want: http.StatusSeeOther},
		{name: "rotation-accepted", want: http.StatusSeeOther, before: func(is *accesstest.Issuer) { is.Primary.Rotate() }},
		{name: "rotated-key", faults: []accesstest.Fault{accesstest.FaultRotatedKey}, before: func(is *accesstest.Issuer) {
			is.Primary.Rotate()
			is.Primary.Rotate()
		}},
		{name: "unknown-kid", faults: []accesstest.Fault{accesstest.FaultUnknownKey}},
		{name: "wrong-nonce", faults: []accesstest.Fault{accesstest.FaultWrongNonce}},
		{name: "wrong-issuer", faults: []accesstest.Fault{accesstest.FaultWrongIssuer}},
		{name: "wrong-audience", faults: []accesstest.Fault{accesstest.FaultWrongAudience}},
		{name: "wrong-azp", claims: map[string]any{"azp": "another-client"}},
		{name: "alg-none", faults: []accesstest.Fault{accesstest.FaultAlgNone}},
		{name: "hs256", faults: []accesstest.Fault{accesstest.FaultHS256}},
		{name: "empty-sub", faults: []accesstest.Fault{accesstest.FaultEmptySubject}},
		{name: "expired-61s", claims: map[string]any{"exp": json.Number("1")}},
		{name: "discovery-endpoints-differ", spec: func(s oauthSpec, _ *accesstest.Issuer) { s["apiUrl"] = s["apiUrl"].(string) + "/" }},
	}
	for _, backend := range oauthBackends {
		for _, c := range cases {
			t.Run(c.name+"/"+backend, func(t *testing.T) {
				is := accesstest.StartIssuer(t)
				w := newOAuthLoginWorld(t, backend, is.Primary.CAPEM(), is.Other.CAPEM())
				spec := issuerSpec(is.Primary)
				if c.spec != nil {
					c.spec(spec, is)
				}
				w.configure(true, map[string]oauthSpec{"corp": spec})
				if c.before != nil {
					// A first sign-in caches the key set the fault then
					// rotates away from.
					is.Primary.Queue(accesstest.Identity{Subject: "warm", Claims: map[string]any{"preferred_username": "warm"}})
					if spec["apiUrl"] == is.Primary.URL()+"/userinfo" {
						w.signIn(w.browser(), "corp", "warm", is.Primary.SignIn)
					}
					c.before(is)
				}
				is.Primary.Queue(accesstest.Identity{Subject: "s", Claims: withName(c.claims, "harry"), Faults: c.faults})
				b := w.browser()
				want := c.want
				if want == 0 {
					want = http.StatusUnauthorized
				}
				if cb := w.callback(b, is.Primary.SignIn, w.choose(b, "corp")); cb.Code != want {
					t.Fatalf("callback: %d, want %d: %s", cb.Code, want, cb.Body)
				}
				if want == http.StatusSeeOther {
					if u, err := w.user("harry"); err != nil || u.Realm != oauthRealm {
						t.Fatalf("control not published: %+v %v", u, err)
					}
					return
				}
				w.noUser("harry")
				if c.name == "wrong-issuer" && is.Other.Calls("/.well-known/openid-configuration")+is.Other.Calls("/jwks") != 0 {
					t.Fatal("the foreign issuer was contacted")
				}
			})
		}
		t.Run("pkce-always-s256/"+backend, func(t *testing.T) {
			// The verifier the server sends is always the one it challenged
			// with, so a differing verifier is proven where the record can
			// be edited: TestUnitOAuthLoginStateRecords/pkce-verifier-differs.
			is := accesstest.StartIssuer(t)
			w := newOAuthLoginWorld(t, backend, is.Primary.CAPEM())
			w.configure(true, map[string]oauthSpec{"corp": issuerSpec(is.Primary)})
			for _, u := range []string{"ivan", "judy"} {
				is.Primary.Queue(accesstest.Identity{Subject: u, Claims: map[string]any{"preferred_username": u}})
				w.signIn(w.browser(), "corp", u, is.Primary.SignIn)
			}
			for _, r := range is.Primary.Requests() {
				if r.CodeChallengeMethod != "S256" || r.Nonce == "" {
					t.Fatalf("authorize request %+v", r)
				}
			}
		})
		t.Run("unknown-state/"+backend, func(t *testing.T) {
			w := newOAuthLoginWorld(t, backend)
			b := w.browser()
			forged := "?state=forged&code=x"
			if rec := b.do(http.MethodGet, nativeOrigin+oidcidp.CallbackPath+forged, "", nil); rec.Code != http.StatusUnauthorized {
				t.Fatalf("%s: %d %s", oidcidp.CallbackPath, rec.Code, rec.Body)
			}
			// Google's former auth/ path serves no sign-in failure page.
			auth := nativeOrigin + "/artifactory/api/auth/oauth2/loginResponse" + forged
			if rec := b.do(http.MethodGet, auth, "", nil); strings.Contains(rec.Body.String(), "Sign-in failed") {
				t.Fatalf("auth/ path served: %d %s", rec.Code, rec.Body)
			}
		})
		t.Run("shared-callback-keeps-type/"+backend, func(t *testing.T) {
			// One callback serves both types; each state is verified as
			// its own record's type: a Google ID token fault is refused by
			// Google's checks and an openId one by openId's.
			is, g := accesstest.StartIssuer(t), accesstest.StartGoogle(t)
			w := newOAuthLoginWorld(t, backend, is.Primary.CAPEM(), g.CAPEM())
			w.configure(true, map[string]oauthSpec{"corp": issuerSpec(is.Primary), "google": modelSpec(g, "example.com")})
			g.Queue(accesstest.OAuthUser{Login: "gil", ID: 5, Email: "gil@example.com", Domain: "example.com"}, accesstest.FaultGoogleWrongNonce)
			b := w.browser()
			if cb := w.callback(b, g.SignIn, w.choose(b, "google")); cb.Code != http.StatusUnauthorized {
				t.Fatalf("Google state with a wrong nonce: %d %s", cb.Code, cb.Body)
			}
			is.Primary.Queue(accesstest.Identity{Subject: "s", Claims: map[string]any{"preferred_username": "kim"}, Faults: []accesstest.Fault{accesstest.FaultWrongNonce}})
			b = w.browser()
			if cb := w.callback(b, is.Primary.SignIn, w.choose(b, "corp")); cb.Code != http.StatusUnauthorized {
				t.Fatalf("openId state with a wrong nonce: %d %s", cb.Code, cb.Body)
			}
			w.noUser("gil@example.com")
			w.noUser("kim")
			want := nativeOrigin + oidcidp.CallbackPath
			for _, r := range g.Requests() {
				if r.Endpoint == "authorize" && r.RedirectURI != want {
					t.Fatalf("Google redirect_uri %q", r.RedirectURI)
				}
			}
			for _, r := range is.Primary.Requests() {
				if r.RedirectURI != want {
					t.Fatalf("openId redirect_uri %q", r.RedirectURI)
				}
			}
		})
		t.Run("google-hd/"+backend, func(t *testing.T) {
			g := accesstest.StartGoogle(t)
			w := newOAuthLoginWorld(t, backend, g.CAPEM())
			w.configure(true, map[string]oauthSpec{"corp": modelSpec(g, "example.com")})
			g.Queue(accesstest.OAuthUser{Login: "l", ID: 9, Email: "leo@other.example", Domain: "other.example"})
			b := w.browser()
			if cb := w.callback(b, g.SignIn, w.choose(b, "corp")); cb.Code != http.StatusUnauthorized {
				t.Fatalf("callback: %d %s", cb.Code, cb.Body)
			}
			w.noUser("leo@other.example")
		})
		t.Run("refused-code/"+backend, func(t *testing.T) {
			m := accesstest.StartUAA(t)
			w := newOAuthLoginWorld(t, backend, m.CAPEM())
			w.configure(true, map[string]oauthSpec{"corp": modelSpec(m, "")})
			m.Queue(accesstest.OAuthUser{Login: "mia", ID: 3}, accesstest.FaultOAuthError)
			b := w.browser()
			if cb := w.callback(b, m.SignIn, w.choose(b, "corp")); cb.Code != http.StatusUnauthorized {
				t.Fatalf("callback: %d %s", cb.Code, cb.Body)
			}
			w.noUser("mia")
		})
		t.Run("state-of-another-provider/"+backend, func(t *testing.T) {
			a, other := accesstest.StartIssuer(t), accesstest.StartIssuer(t)
			w := newOAuthLoginWorld(t, backend, a.Primary.CAPEM(), other.Primary.CAPEM())
			w.configure(true, map[string]oauthSpec{"a": issuerSpec(a.Primary), "b": issuerSpec(other.Primary)})
			b := w.browser()
			state := mustQuery(t, w.choose(b, "a"), "state")
			// The browser started with provider a; a flow record for the
			// same state through provider b answers with b's identity, which
			// the session's pending sign-in (for a) refuses.
			var pb nativeloginhttp.Provider
			for _, p := range w.rt.SignIn(t.Context()) {
				if p.Ref().Name == "b" {
					pb = p
				}
			}
			authorize, err := pb.Redirect(t.Context(), state)
			if err != nil {
				t.Fatal(err)
			}
			other.Primary.Queue(accesstest.Identity{Subject: "s", Claims: map[string]any{"preferred_username": "nina"}})
			if cb := w.callback(b, other.Primary.SignIn, authorize); cb.Code != http.StatusBadRequest {
				t.Fatalf("callback: %d %s", cb.Code, cb.Body)
			}
			w.noUser("nina")
		})
	}
}

func withName(claims map[string]any, name string) map[string]any {
	out := map[string]any{"preferred_username": name}
	for k, v := range claims {
		out[k] = v
	}
	return out
}

func mustQuery(t *testing.T, raw, key string) string {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil || u.Query().Get(key) == "" {
		t.Fatalf("%s has no %s: %v", raw, key, err)
	}
	return u.Query().Get(key)
}

// TestAccOAuthLoginSessionFollowsSettings ends an OAuth browser session at
// the next request after each settings change that moves the provider off
// the revision it signed in under, and after a restart with native login
// off no callback is served and no provider counts.
func TestAccOAuthLoginSessionFollowsSettings(t *testing.T) {
	for _, backend := range oauthBackends {
		t.Run(backend, func(t *testing.T) {
			is := accesstest.StartIssuer(t)
			w := newOAuthLoginWorld(t, backend, is.Primary.CAPEM())
			spec := issuerSpec(is.Primary)
			for _, change := range []struct {
				name  string
				apply func()
			}{
				{"provider-write", func() {
					spec["id"] = oauthLoginClient
					spec["secret"] = oauthLoginSecret + "-rotated"
					w.configure(true, map[string]oauthSpec{"corp": spec})
				}},
				{"provider-disabled", func() { spec["enabled"] = false; w.configure(true, map[string]oauthSpec{"corp": spec}) }},
				{"provider-removed", func() { w.configure(true, nil) }},
				{"integration-off", func() { w.configureSwitches(false, true, map[string]oauthSpec{"corp": spec}) }},
			} {
				spec = issuerSpec(is.Primary)
				w.configure(true, map[string]oauthSpec{"corp": spec})
				is.Primary.Queue(accesstest.Identity{Subject: "s", Claims: map[string]any{"preferred_username": "olga"}})
				b := w.browser()
				w.signIn(b, "corp", "olga", is.Primary.SignIn)
				tab := func() *httptest.ResponseRecorder {
					n := w.browser()
					n.jar["aw_sso_session"] = b.jar["aw_sso_session"]
					return n.open()
				}
				if page := tab(); !strings.Contains(page.Body.String(), "Signed in as olga") {
					t.Fatalf("%s: the session did not sign a second tab in: %s", change.name, page.Body)
				}
				change.apply()
				if page := tab(); strings.Contains(page.Body.String(), "Signed in as") {
					t.Fatalf("%s: the session outlived the change: %s", change.name, page.Body)
				}
			}
			// With native login off after a restart the stored provider
			// signs no one in: no callback and no external source counts.
			w.configure(true, map[string]oauthSpec{"corp": issuerSpec(is.Primary)})
			if err := w.rt.Close(context.Background()); err != nil {
				t.Fatal(err)
			}
			off := w.config
			off.NativeLogin.Enabled = false
			rt := harness.OpenApp(t, off, w.opts)
			t.Cleanup(func() { _ = rt.Close(context.Background()) })
			if on, err := rt.External.Enabled(t.Context()); err != nil || on {
				t.Fatalf("an OAuth provider counts with native login off: %v %v", on, err)
			}
			if len(rt.SignIn(t.Context())) != 0 && rt.SignIn(t.Context())[0].Available(t.Context()) {
				t.Fatal("a provider is available with native login off")
			}
			h := harness.Router(harness.Config{
				Store: rt.Store, Auth: rt.Auth, Tokens: rt.Tokens, Blobs: rt.Blobs, Keys: rt.Keys,
				Logger: slog.New(slog.DiscardHandler), External: rt.External,
				SignInProviders: rt.SignIn, SignInAdapters: rt.SignInAdapters,
			})
			if rec := do(t, h, http.MethodGet, oidcidp.CallbackPath+"?state=x&code=y", nil, ""); strings.Contains(rec.Body.String(), "Sign-in failed") {
				t.Fatalf("%s served with native login off: %d %s", oidcidp.CallbackPath, rec.Code, rec.Body)
			}
		})
	}
}

// TestAccOAuthLoginInternalPasswordDefault moves TestAccOAuthSettingsInert's
// assertion to the sign-in it waited for: enabling a provider that signs in
// writes the never-written internal password switch off, as JFrog's
// "Enabling OAuth disables internal password authentication by default";
// tokens keep working, and an administrator's explicit value is kept on
// every later save.
func TestAccOAuthLoginInternalPasswordDefault(t *testing.T) {
	const switchPath = "/access/api/v1/config/security/authentication/basic_authentication_enabled"
	for _, backend := range oauthBackends {
		t.Run(backend, func(t *testing.T) {
			is := accesstest.StartIssuer(t)
			w := newOAuthLoginWorld(t, backend, is.Primary.CAPEM())
			w.wantLogin("a local user's password before OAuth", basic("dev", devPassword), http.StatusNotFound)
			var on bool
			if err := w.rt.Store.Settings().Get(t.Context(), settings.SettingBasicAuthEnabled, &on); !errors.Is(err, kernel.ErrNotFound) {
				t.Fatalf("the switch was written before any provider: %v %v", on, err)
			}
			w.configure(true, map[string]oauthSpec{"corp": issuerSpec(is.Primary)})
			if err := w.rt.Store.Settings().Get(t.Context(), settings.SettingBasicAuthEnabled, &on); err != nil || on {
				t.Fatalf("switch after enabling a provider: %v %v", on, err)
			}
			w.wantLogin("a local user's password with OAuth on", basic("dev", devPassword), http.StatusUnauthorized)
			ldapCall(t, w.h, http.MethodGet, secUsers, w.admin, "", http.StatusOK)

			// With the last provider removed and no LDAP connection, nothing
			// external can sign in, so the next password login turns the
			// switch back on (ID-02's force-on path).
			w.configure(true, nil)
			w.wantLogin("a local user's password with no provider left", basic("dev", devPassword), http.StatusNotFound)
			if err := w.rt.Store.Settings().Get(t.Context(), settings.SettingBasicAuthEnabled, &on); err != nil || !on {
				t.Fatalf("switch after the last provider went: %v %v", on, err)
			}
			ldapCall(t, w.h, http.MethodGet, secUsers, w.admin, "", http.StatusOK)

			ldapCall(t, w.h, http.MethodPut, switchPath, w.admin, `{"enabled":true}`, http.StatusOK)
			w.configure(true, map[string]oauthSpec{"corp": issuerSpec(is.Primary), "second": issuerSpec(is.Primary)})
			if err := w.rt.Store.Settings().Get(t.Context(), settings.SettingBasicAuthEnabled, &on); err != nil || !on {
				t.Fatalf("the administrator's value was overwritten: %v %v", on, err)
			}
			w.wantLogin("a local user's password, switched back on", basic("dev", devPassword), http.StatusNotFound)
			ldapCall(t, w.h, http.MethodGet, secUsers, w.admin, "", http.StatusOK)
		})
	}
}

// TestAccOAuthLoginWorkloadSeparation keeps human OAuth and workload OIDC
// apart (ADR 0019): an ID token the sign-in provider issues is no bearer
// credential and no workload exchange's subject token, and a sign-in
// configures no workload provider.
func TestAccOAuthLoginWorkloadSeparation(t *testing.T) {
	for _, backend := range oauthBackends {
		t.Run(backend, func(t *testing.T) {
			is := accesstest.StartIssuer(t)
			w := newOAuthLoginWorld(t, backend, is.Primary.CAPEM())
			w.configure(true, map[string]oauthSpec{"corp": issuerSpec(is.Primary)})
			is.Primary.Queue(accesstest.Identity{Subject: "s", Claims: map[string]any{"preferred_username": "pat"}})
			w.signIn(w.browser(), "corp", "pat", is.Primary.SignIn)

			raw := w.issuerIDToken(is.Primary, "quinn")
			if rec := do(t, w.h, http.MethodGet, secAPIKey, bearerAuth(raw), ""); rec.Code != http.StatusUnauthorized {
				t.Fatalf("an OAuth ID token as a bearer: %d %s", rec.Code, rec.Body)
			}
			body, _ := json.Marshal(map[string]string{
				"grant_type":         "urn:ietf:params:oauth:grant-type:token-exchange",
				"subject_token_type": "urn:ietf:params:oauth:token-type:id_token",
				"subject_token":      raw, "provider_name": "corp",
			})
			if rec := do(t, w.h, http.MethodPost, "/access/api/v1/oidc/token",
				map[string]string{"Content-Type": "application/json"}, string(body)); rec.Code == http.StatusOK {
				t.Fatalf("an OAuth ID token exchanged as a workload's: %s", rec.Body)
			}
			if out := ldapCall(t, w.h, http.MethodGet, "/access/api/v1/oidc", w.admin, "", http.StatusOK); strings.TrimSpace(out) != "[]" {
				t.Fatalf("a sign-in configured a workload provider: %s", out)
			}
			// A workload configuration of the same issuer is no sign-in
			// provider, and the sign-in's ID token (audience the OAuth
			// client) passes no exchange through it either.
			ldapCall(t, w.h, http.MethodPost, "/access/api/v1/oidc", w.admin,
				`{"name":"ci","issuer_url":"`+is.Primary.URL()+`","provider_type":"generic","audience":"jfrog"}`, http.StatusOK)
			if page := w.browser().open(); strings.Count(page.Body.String(), "Sign in with") != 1 || strings.Contains(page.Body.String(), "Sign in with ci") {
				t.Fatalf("a workload configuration is offered: %s", page.Body)
			}
			body, _ = json.Marshal(map[string]string{
				"grant_type":         "urn:ietf:params:oauth:grant-type:token-exchange",
				"subject_token_type": "urn:ietf:params:oauth:token-type:id_token",
				"subject_token":      raw, "provider_name": "ci", "provider_type": "GenericOidc",
			})
			if rec := do(t, w.h, http.MethodPost, "/access/api/v1/oidc/token",
				map[string]string{"Content-Type": "application/json"}, string(body)); rec.Code == http.StatusOK {
				t.Fatalf("an OAuth ID token exchanged through a workload configuration of its issuer: %s", rec.Body)
			}
			w.noUser("quinn")
		})
	}
}

// issuerIDToken runs an authorization at p outside this server, as a
// client holding the sign-in's client credentials would, and returns the
// ID token p issues for user.
func (w *oauthLoginWorld) issuerIDToken(p *accesstest.OIDCProvider, user string) string {
	w.t.Helper()
	p.Queue(accesstest.Identity{Subject: "sub-" + user, Claims: map[string]any{"preferred_username": user}})
	q := url.Values{
		"response_type": {"code"}, "client_id": {oauthLoginClient}, "redirect_uri": {nativeOrigin + oidcidp.CallbackPath},
		"scope": {"openid"}, "state": {"outside"}, "nonce": {"outside"},
		"code_challenge": {"E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"}, "code_challenge_method": {"S256"},
	}
	back, err := p.SignIn(w.t.Context(), w.idp, p.URL()+"/authorize?"+q.Encode())
	if err != nil {
		w.t.Fatal(err)
	}
	form := url.Values{
		"grant_type": {"authorization_code"}, "code": {back.Query().Get("code")}, "redirect_uri": {nativeOrigin + oidcidp.CallbackPath},
		"code_verifier": {"dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"},
	}
	req, err := http.NewRequestWithContext(w.t.Context(), http.MethodPost, p.URL()+"/token", strings.NewReader(form.Encode()))
	if err != nil {
		w.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth(oauthLoginClient, oauthLoginSecret)
	resp, err := w.idp.Do(req)
	if err != nil {
		w.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		IDToken string `json:"id_token"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&out) != nil || out.IDToken == "" {
		w.t.Fatalf("token endpoint: %d", resp.StatusCode)
	}
	return out.IDToken
}

// TestAccOAuthLoginOriginsEnforced holds ruling R18: the approval page's
// form-action admits the provider's authUrl origin only, never tokenUrl's
// or apiUrl's, and the choice redirects there.
func TestAccOAuthLoginOriginsEnforced(t *testing.T) {
	for _, backend := range oauthBackends {
		t.Run(backend, func(t *testing.T) {
			is := accesstest.StartIssuer(t)
			w := newOAuthLoginWorld(t, backend, is.Primary.CAPEM())
			spec := issuerSpec(is.Primary)
			spec["tokenUrl"], spec["apiUrl"] = "https://token.invalid/token", "https://api.invalid/userinfo"
			w.configure(true, map[string]oauthSpec{"corp": spec})
			b := w.browser()
			page := b.open()
			csp := page.Header().Get("Content-Security-Policy")
			if !strings.Contains(csp, " "+is.Primary.URL()+";") && !strings.Contains(csp, " "+is.Primary.URL()+" ") {
				t.Fatalf("authUrl's origin not admitted: %s", csp)
			}
			for _, other := range []string{"https://token.invalid", "https://api.invalid"} {
				if strings.Contains(csp, other) {
					t.Fatalf("%s admitted: %s", other, csp)
				}
			}
			if to := w.choose(b, "corp"); !strings.HasPrefix(to, is.Primary.URL()+"/authorize?") {
				t.Fatalf("the choice redirected to %s", to)
			}

			// A source whose provider declares another origin: ID-03
			// refuses the redirect before the browser reaches the issuer.
			moved := func(ctx context.Context) []nativeloginhttp.Provider {
				var out []nativeloginhttp.Provider
				for _, p := range w.rt.SignIn(ctx) {
					out = append(out, elsewhere{p})
				}
				return out
			}
			before := len(is.Primary.Requests())
			h := oauthLoginRouter(w.rt, moved)
			nb := newNativeBrowser(t, h)
			wb := &ssoBrowser{t: t, h: h, page: nb.page, poll: nb.poll, jar: map[string]*http.Cookie{}}
			if page := wb.open(); !strings.Contains(page.Body.String(), "Sign in with corp") {
				t.Fatalf("corp not offered: %s", page.Body)
			}
			rec := wb.post(wb.page, url.Values{"action": {"sso"}, "provider": {"oauth:corp"}})
			if rec.Code != http.StatusBadRequest || rec.Header().Get("Location") != "" {
				t.Fatalf("a redirect outside Origins: %d %v", rec.Code, rec.Header())
			}
			if len(is.Primary.Requests()) != before {
				t.Fatal("the issuer received an authorize request")
			}
		})
	}
}

// elsewhere is a provider that declares an origin its Redirect never uses.
type elsewhere struct{ nativeloginhttp.Provider }

func (elsewhere) Origins(context.Context) []string { return []string{"https://elsewhere.example"} }

// TestAccOAuthLoginLogout is OIDC logout over the runtime (research 44,
// XR-12; owner decision 26): sign-out redirects to the issuer's
// end_session_endpoint with the session's ID token, the client and the
// approval page; a back-channel logout token ends the session it names,
// once, and its reuse is refused; no front-channel route is served; and
// Google, whose discovery names no end-session endpoint, signs out locally.
func TestAccOAuthLoginLogout(t *testing.T) {
	for _, backend := range oauthBackends {
		t.Run(backend, func(t *testing.T) {
			is := accesstest.StartIssuer(t)
			google := accesstest.StartGoogle(t)
			w := newOAuthLoginWorld(t, backend, is.Primary.CAPEM(), google.CAPEM())
			w.configure(true, map[string]oauthSpec{"corp": issuerSpec(is.Primary), "google": modelSpec(google, "example.com")})
			signIn := func(sid string) *ssoBrowser {
				t.Helper()
				is.Primary.Queue(accesstest.Identity{Subject: "s-olga", Claims: map[string]any{"preferred_username": "olga", "sid": sid}})
				b := w.browser()
				w.signIn(b, "corp", "olga", is.Primary.SignIn)
				return b
			}
			// tab opens a new approval with b's SSO cookie, or the one b
			// held before sign-out removed it.
			held := map[*ssoBrowser]*http.Cookie{}
			tab := func(b *ssoBrowser) string {
				if c := b.jar["aw_sso_session"]; c != nil {
					held[b] = c
				}
				n := w.browser()
				n.jar["aw_sso_session"] = held[b]
				return n.open().Body.String()
			}
			t.Run("end-session-redirect", func(t *testing.T) {
				b := signIn("sid-1")
				tab(b)
				rec := b.post(b.action, url.Values{"action": {"logout"}})
				loc, err := url.Parse(rec.Header().Get("Location"))
				if rec.Code != http.StatusSeeOther || err != nil || b.jar["aw_sso_session"] != nil {
					t.Fatalf("sign-out: %d %v", rec.Code, rec.Header())
				}
				q := loc.Query()
				if loc.Scheme+"://"+loc.Host+loc.Path != is.Primary.URL()+"/logout" || q.Get("id_token_hint") == "" ||
					q.Get("client_id") != oauthLoginClient || q.Get("post_logout_redirect_uri") != nativeOrigin+oidcidp.PostLogoutPath {
					t.Fatalf("end-session redirect %s", loc)
				}
				if body := tab(b); strings.Contains(body, "Signed in as") {
					t.Fatal("the session outlived sign-out")
				}
			})
			t.Run("backchannel-reused-jti-refused", func(t *testing.T) {
				kept, ended := signIn("sid-kept"), signIn("sid-ended")
				raw, err := is.Primary.LogoutToken(oauthLoginClient, map[string]any{"sub": "s-olga", "sid": "sid-ended"})
				if err != nil {
					t.Fatal(err)
				}
				path := strings.Replace(oidcidp.BackchannelPath, "{provider}", "corp", 1)
				post := func() *httptest.ResponseRecorder {
					return do(t, w.h, http.MethodPost, path, map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
						url.Values{"logout_token": {raw}}.Encode())
				}
				if rec := post(); rec.Code != http.StatusOK {
					t.Fatalf("logout: %d %s", rec.Code, rec.Body)
				}
				if body := tab(ended); strings.Contains(body, "Signed in as") {
					t.Fatal("the named session outlived back-channel logout")
				}
				if body := tab(kept); !strings.Contains(body, "Signed in as olga") {
					t.Fatal("another session of the subject ended")
				}
				if rec := post(); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid_request") {
					t.Fatalf("reused jti: %d %s", rec.Code, rec.Body)
				}
			})
			t.Run("front-channel-absent", func(t *testing.T) {
				b := signIn("sid-front")
				b.do(http.MethodGet, "/ui/native-login/oauth/corp/frontchannel-logout?iss="+url.QueryEscape(is.Primary.URL())+"&sid=sid-front", "", nil)
				if body := tab(b); !strings.Contains(body, "Signed in as olga") {
					t.Fatal("a front-channel request ended the session")
				}
			})
			t.Run("google-signs-out-locally", func(t *testing.T) {
				google.Queue(accesstest.OAuthUser{Login: "g", ID: 9, Email: "gina@example.com", Domain: "example.com"})
				b := w.browser()
				w.signIn(b, "google", "gina@example.com", google.SignIn)
				rec := b.post(b.action, url.Values{"action": {"logout"}})
				// No provider redirect: the signed-out page, the session cookie cleared.
				if rec.Code != http.StatusOK || rec.Header().Get("Location") != "" || b.jar["aw_sso_session"] != nil {
					t.Fatalf("google sign-out: %d %v", rec.Code, rec.Header())
				}
			})
		})
	}
}
