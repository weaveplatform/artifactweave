package access_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/beevik/etree"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	nativeloginhttp "github.com/weaveplatform/artifactweave/internal/access/adapters/http/login"
	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/app"
	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
	platformsettings "github.com/weaveplatform/artifactweave/internal/platform/settings"
	"github.com/weaveplatform/artifactweave/pkg/containertest"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

const (
	samlACS      = "/ui/api/v1/auth/saml/loginResponse/"
	samlMetadata = "/ui/api/v1/auth/saml/metadata/"
	// samlLegacyACS is 7.x's older ACS, which names no setting.
	samlLegacyACS = "/artifactory/ui/saml/loginResponse"
)

// lockedBuffer is a log sink the server's goroutines write concurrently.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p) //nolint:wrapcheck // bytes.Buffer never fails
}

func (b *lockedBuffer) String() string { b.mu.Lock(); defer b.mu.Unlock(); return b.buf.String() }

// samlWorld is a runtime on one backend, opened as serve opens it with
// native login on, behind a router built from the runtime's sign-in
// sources and adapters as serve builds it, with QUA-01's SAML IdP.
type samlWorld struct {
	t      *testing.T
	cfg    config.Config
	rt     *harness.Runtime
	h      http.Handler
	idp    *accesstest.SAMLIdP
	client *http.Client
	log    *lockedBuffer
	// admin is the bootstrap administrator's admin-scoped token.
	admin map[string]string
	open  bool
	// wrap, when set, replaces the router's provider source.
	wrap func(nativeloginhttp.Source) nativeloginhttp.Source
	// ldapCA, when set, is the roots the LDAP client trusts.
	ldapCA *x509.CertPool
	// tuneOpts and tuneRouter, when set, adjust the runtime's options and
	// the router's configuration at every start, for a world that runs the
	// other provider kinds beside SAML (scim_first_signin_test.go).
	tuneOpts   func(*app.RuntimeOptions)
	tuneRouter func(*harness.Config)
}

func newSAMLWorld(t *testing.T, backend string, tune ...func(*samlWorld)) *samlWorld {
	t.Helper()
	cfg := ldapWorldConfig(t, backend)
	cfg.NativeLogin.Enabled, cfg.NativeLogin.Origin = true, nativeOrigin
	w := &samlWorld{t: t, cfg: cfg, idp: accesstest.StartSAMLIdP(t), log: &lockedBuffer{}, admin: basic("admin", "pw")}
	for _, f := range tune {
		f(w)
	}
	tr := http.DefaultTransport.(*http.Transport).Clone() //nolint:forcetypeassert // the standard library's
	tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: w.idp.Primary.CertPool()}
	w.client = &http.Client{Transport: tr}
	w.start()
	t.Cleanup(func() {
		if w.open {
			_ = w.rt.Close(context.Background())
		}
	})
	// An enabled setting turns internal passwords off, as 7.x does, so the
	// administrator acts by token from here on.
	var issued struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal([]byte(ldapCall(t, w.h, http.MethodPost, "/access/api/v1/tokens", w.admin,
		`{"scope":"applied-permissions/admin"}`, http.StatusOK)), &issued); err != nil || issued.AccessToken == "" {
		t.Fatalf("admin token: %v %+v", err, issued)
	}
	w.admin = bearerAuth(issued.AccessToken)
	ctx := t.Context()
	for _, g := range []string{"Ops", "ops", "kept"} {
		if err := w.rt.Store.Groups().Create(ctx, accesstest.Group{Name: g}); err != nil {
			t.Fatal(err)
		}
	}
	for _, r := range []repo.Config{{Key: "libs-local", Class: repo.Local}, {Key: "npm-login", Class: repo.Local, PackageType: repo.NPM}} {
		if err := w.rt.Store.Repos().Create(ctx, *repo.Defaults(&r)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.rt.Store.Permissions().Create(ctx, accesstest.Permission{
		Name: "ops-read",
		Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
			Actions: accesstest.Grants{Groups: map[string]api.Actions{"Ops": api.ActionRead}},
			Targets: map[string]accesstest.Target{"libs-local": {Include: []string{"**"}}},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	ldapCall(t, w.h, http.MethodPut, "/artifactory/libs-local/ops/read.txt", w.admin, "for Ops", http.StatusCreated)
	return w
}

// start opens the runtime over w.cfg, logging to w.log, and builds the
// router over it.
func (w *samlWorld) start() {
	w.t.Helper()
	opts := harness.AppOptions()
	opts.LDAPRootCAs = w.ldapCA
	if w.tuneOpts != nil {
		w.tuneOpts(&opts)
	}
	w.rt = harness.OpenAppLogged(w.t, w.cfg, opts, slog.New(slog.NewJSONHandler(w.log, nil)))
	w.open = true
	s := w.cfg.Access()
	providers := w.rt.SignIn
	if w.wrap != nil {
		providers = w.wrap(providers)
	}
	c := harness.Config{
		Store: w.rt.Store, Auth: w.rt.Auth, Tokens: w.rt.Tokens, Blobs: w.rt.Blobs, Keys: w.rt.Keys, LDAP: w.rt.LDAP,
		PasswordHash: testHash, Logger: slog.New(slog.NewJSONHandler(w.log, nil)), AllowBasicAuthTokens: true,
		NativeLoginEnabled: s.NativeLoginEnabled, NativeLoginOrigin: s.NativeLoginOrigin,
		NativeLoginSessionIdle: s.NativeLoginSessionIdle, NativeLoginSessionLifetime: s.NativeLoginSessionLifetime,
		NPMLoginTokenExpiry: s.NativeLoginTokenExpiry,
		External:            w.rt.External, SignInProviders: providers, SignInAdapters: w.rt.SignInAdapters,
	}
	if w.tuneRouter != nil {
		w.tuneRouter(&c)
	}
	w.h = harness.Router(c)
}

// restart closes the runtime and opens another on the same database after
// mutate, as a restart with a changed configuration.
func (w *samlWorld) restart(mutate func(*config.Config)) {
	w.t.Helper()
	if err := w.rt.Close(context.Background()); err != nil {
		w.t.Fatal(err)
	}
	w.open = false
	if mutate != nil {
		mutate(&w.cfg)
	}
	w.start()
}

// plan is a setting named name on Primary that creates users, reads mail
// and syncs groups.
func (w *samlWorld) plan(name string) providerSAML {
	return providerSAML{
		Name: name, EnableIntegration: true, LoginURL: w.idp.Primary.SSOURL(), LogoutURL: "https://logout.idp.example/slo",
		Certificate: w.idp.Primary.Certificate(), ServiceProviderName: w.idp.Primary.EntityID(),
		AutoUserCreation: true, AllowUserToAccessProfile: true, VerifyAudienceRestriction: true,
		SyncGroups: true, GroupAttribute: "groups", EmailAttribute: "mail",
	}
}

func (w *samlWorld) create(p providerSAML) {
	w.t.Helper()
	ldapCall(w.t, w.h, http.MethodPost, samlPath, w.admin, p.body(w.t), http.StatusCreated)
}

func (w *samlWorld) put(p providerSAML) {
	w.t.Helper()
	ldapCall(w.t, w.h, http.MethodPut, samlPath+"/"+p.Name, w.admin, p.body(w.t), http.StatusOK)
}

// trust registers name's SP metadata, as served, with Primary.
func (w *samlWorld) trust(name string) []byte {
	w.t.Helper()
	md := w.call(http.MethodGet, samlMetadata+name, "", nil)
	if md.Code != http.StatusOK {
		w.t.Fatal("metadata", md.Code, md.Body)
	}
	if err := w.idp.Primary.Trust(md.Body.Bytes()); err != nil {
		w.t.Fatal(err)
	}
	return md.Body.Bytes()
}

func (w *samlWorld) call(method, target, body string, headers map[string]string) *httptest.ResponseRecorder {
	w.t.Helper()
	r := httptest.NewRequestWithContext(w.t.Context(), method, target, strings.NewReader(body))
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	w.h.ServeHTTP(rec, r)
	return rec
}

func (w *samlWorld) browser() *ssoBrowser {
	nb := newNativeBrowser(w.t, w.h)
	return &ssoBrowser{t: w.t, h: w.h, page: nb.page, poll: nb.poll, jar: map[string]*http.Cookie{}}
}

// samlChoose opens b's approval page, chooses the SAML setting name, follows
// the redirect to Primary, which answers for id, and returns the IdP's
// answer for the browser to post.
func (w *samlWorld) samlChoose(b *ssoBrowser, name string, id accesstest.SAMLIdentity) accesstest.SAMLAnswer {
	w.t.Helper()
	b.open()
	rec := b.post(b.page, url.Values{"action": {"sso"}, "provider": {"saml:" + name}})
	target := rec.Header().Get("Location")
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(target, w.idp.Primary.SSOURL()+"?") {
		w.t.Fatal("sign-in choice", rec.Code, rec.Header(), rec.Body)
	}
	w.idp.Primary.Queue(id)
	a, err := w.idp.Primary.SignIn(w.t.Context(), w.client, target)
	if err != nil {
		w.t.Fatal("IdP", err)
	}
	return a
}

// acs posts a to name's ACS as the browser does: a cross-site POST with
// no credential and no CSRF value.
func (w *samlWorld) acs(b *ssoBrowser, name string, a accesstest.SAMLAnswer) *httptest.ResponseRecorder {
	w.t.Helper()
	rec := b.do(http.MethodPost, samlACS+name, a.Form().Encode(), map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	b.complete = rec.Header().Get("Location")
	return rec
}

// samlSignIn runs a whole sign-in of id through name and returns the
// consent page, failing unless it names user.
func (w *samlWorld) samlSignIn(b *ssoBrowser, name, user string, id accesstest.SAMLIdentity) {
	w.t.Helper()
	a := w.samlChoose(b, name, id)
	if rec := w.acs(b, name, a); rec.Code != http.StatusSeeOther || !strings.HasPrefix(b.complete, nativeOrigin+"/ui/native-login/sso/complete?c=") {
		w.t.Fatal("ACS", rec.Code, rec.Header(), rec.Body)
	}
	page := b.finish()
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "Signed in as "+user+" via "+name) {
		w.t.Fatal("completion", page.Code, page.Body)
	}
}

func alice() accesstest.SAMLIdentity {
	return accesstest.SAMLIdentity{
		NameID: "alice", Format: "urn:oasis:names:tc:SAML:1.1:nameid-format:unspecified",
		Attributes: map[string][]string{"mail": {"alice@example.test"}, "groups": {"Ops", "Ghost"}},
	}
}

func (w *samlWorld) enabled() bool {
	w.t.Helper()
	on, err := w.rt.External.Enabled(w.t.Context())
	if err != nil {
		w.t.Fatal(err)
	}
	return on
}

// noUser fails if name was stored.
func (w *samlWorld) noUser(name string) {
	w.t.Helper()
	if _, err := w.rt.Store.Users().Get(w.t.Context(), name); !errors.Is(err, kernel.ErrNotFound) {
		w.t.Fatalf("%s was stored: %v", name, err)
	}
}

// approves reports whether b's SSO session, in a new tab of a new npm
// login, opens that login's approval as alice.
func (w *samlWorld) approves(b *ssoBrowser) bool {
	w.t.Helper()
	tab := (&ssoWorld{t: w.t, h: w.h}).tab(b)
	return strings.Contains(tab.do(http.MethodGet, tab.page, "", nil).Body.String(), "Signed in as alice")
}

// approveAndRedeem approves b's pending npm login and returns the token.
func approveAndRedeem(t *testing.T, b *ssoBrowser) string {
	t.Helper()
	if rec := b.approve(); rec.Code != http.StatusOK {
		t.Fatal("consent", rec.Code, rec.Body)
	}
	code, raw := b.redeem()
	if code != http.StatusOK || raw == "" {
		t.Fatal("redeem", code)
	}
	return raw
}

// TestAccSAMLLoginCreatedAfterStart: a setting created through the API
// after start is offered on the next approval page, signs alice in and
// publishes her, and counts as an enabled provider; once deleted it is not
// counted, and the old flow's callback refuses.
func TestAccSAMLLoginCreatedAfterStart(t *testing.T) {
	eachBackend(t, func(t *testing.T, backend string) {
		w := newSAMLWorld(t, backend)
		if w.enabled() {
			t.Fatal("enabled before any setting")
		}
		b := w.browser()
		if page := b.open(); strings.Contains(page.Body.String(), "Sign in with corp") {
			t.Fatal("offered before it exists")
		}
		w.create(w.plan("corp"))
		w.trust("corp")
		if page := b.open(); !strings.Contains(page.Body.String(), "Sign in with corp") {
			t.Fatal("not offered after create", page.Body)
		}
		w.samlSignIn(b, "corp", "alice", alice())
		u, err := w.rt.Store.Users().Get(t.Context(), "alice")
		if err != nil || u.Realm != "saml" {
			t.Fatalf("not published: %+v %v", u, err)
		}
		if !w.enabled() {
			t.Fatal("an enabled setting is not counted")
		}
		stale := w.browser()
		a := w.samlChoose(stale, "corp", alice())
		ldapCall(t, w.h, http.MethodDelete, samlPath+"/corp", w.admin, "", http.StatusNoContent)
		if w.enabled() {
			t.Fatal("a deleted setting is counted")
		}
		if rec := w.acs(stale, "corp", a); rec.Code != http.StatusNotFound {
			t.Fatal("deleted setting's ACS", rec.Code, rec.Body)
		}
	})
}

// TestAccSAMLLoginSignIn: alice signs in with the SAML realm and her email;
// Ops joins Ops and not ops, Ghost is not created; the membership is the
// provider's, and neither it nor one an administrator added is removed by an
// assertion without groups; Ops's read applies; an assertion naming the bootstrap
// admin is refused and admin is unchanged.
func TestAccSAMLLoginSignIn(t *testing.T) {
	eachBackend(t, func(t *testing.T, backend string) {
		w := newSAMLWorld(t, backend)
		ctx := t.Context()
		w.create(w.plan("corp"))
		w.trust("corp")
		b := w.browser()
		w.samlSignIn(b, "corp", "alice", alice())
		u, err := w.rt.Store.Users().Get(ctx, "alice")
		if err != nil || u.Realm != "saml" || u.Email != "alice@example.test" || !slices.Contains(u.Groups, "Ops") || slices.Contains(u.Groups, "ops") {
			t.Fatalf("published %+v %v", u, err)
		}
		if _, err := w.rt.Store.Groups().Get(ctx, "Ghost"); !errors.Is(err, kernel.ErrNotFound) {
			t.Fatal("an unknown group was created", err)
		}
		owned, err := w.rt.Store.ExternalMemberships().Owned(ctx, "saml:corp", "alice")
		if err != nil || !slices.Equal(owned, []string{"Ops"}) {
			t.Fatal("provider-owned memberships", owned, err)
		}
		raw := approveAndRedeem(t, b)
		if rec := w.call(http.MethodGet, "/artifactory/libs-local/ops/read.txt", "", bearerAuth(raw)); rec.Code != http.StatusOK {
			t.Fatal("Ops's read", rec.Code, rec.Body)
		}
		// An administrator adds kept; the next assertion names no group.
		// Owner decision 19 (research 44 XR-06) makes sign-in add-only, as
		// 7.x is for SAML: both memberships stay.
		ldapCall(t, w.h, http.MethodPatch, "/access/api/v2/users/alice/groups", w.admin, `{"add":["kept"]}`, http.StatusOK)
		dropped := alice()
		dropped.Attributes["groups"] = nil
		w.samlSignIn(w.browser(), "corp", "alice", dropped)
		u, _ = w.rt.Store.Users().Get(ctx, "alice")
		if !slices.Contains(u.Groups, "kept") || !slices.Contains(u.Groups, "Ops") {
			t.Fatal("a sign-in removed a membership", u.Groups)
		}

		before, err := w.rt.Store.Users().Get(ctx, "admin")
		if err != nil {
			t.Fatal(err)
		}
		admin := alice()
		admin.NameID = "admin"
		ab := w.browser()
		a := w.samlChoose(ab, "corp", admin)
		// ID-03 answers a publication refusal 400, with no completion.
		if rec := w.acs(ab, "corp", a); rec.Code != http.StatusBadRequest || ab.complete != "" {
			t.Fatal("an assertion naming admin signed in", rec.Code, rec.Header())
		}
		after, _ := w.rt.Store.Users().Get(ctx, "admin")
		if after.Realm != before.Realm || !slices.Equal(after.Groups, before.Groups) {
			t.Fatalf("admin changed: %+v -> %+v", before, after)
		}
	})
}

// TestAccSAMLLoginNativeApproval: npm and Terraform approve through a SAML
// session; a second POST of the same Response fails, a reused poll answers
// 400 and a reused code invalid_grant; with auto_user_creation off the
// transient user is refused approval with the page's message.
func TestAccSAMLLoginNativeApproval(t *testing.T) {
	eachBackend(t, func(t *testing.T, backend string) {
		w := newSAMLWorld(t, backend)
		w.create(w.plan("corp"))
		w.trust("corp")
		b := w.browser()
		a := w.samlChoose(b, "corp", alice())
		if rec := w.acs(b, "corp", a); rec.Code != http.StatusSeeOther {
			t.Fatal("ACS", rec.Code, rec.Body)
		}
		if page := b.finish(); page.Code != http.StatusOK {
			t.Fatal("completion", page.Code, page.Body)
		}
		if rec := w.acs(b, "corp", a); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != nativeOrigin+"/ui/native-login" {
			t.Fatal("a resubmitted Response", rec.Code, rec.Header())
		}
		raw := approveAndRedeem(t, b)
		if code, again := b.redeem(); code != http.StatusBadRequest || again != "" {
			t.Fatal("a reused poll", code)
		}
		if err := w.rt.Tokens.RevokeValue(t.Context(), raw); err != nil {
			t.Fatal(err)
		}
		if rec := w.call(http.MethodGet, "/artifactory/libs-local/ops/read.txt", "", bearerAuth(raw)); rec.Code != http.StatusUnauthorized {
			t.Fatal("a revoked token", rec.Code)
		}

		tf := &ssoBrowser{t: t, h: w.h, jar: map[string]*http.Cookie{}}
		query := url.Values{
			"response_type": {"code"}, "client_id": {"terraform-cli"}, "redirect_uri": {"http://localhost:10000/login"},
			"state": {"bound"}, "code_challenge": {"E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"}, "code_challenge_method": {"S256"},
		}
		rec := tf.do(http.MethodGet, "/ui/terraform/oauth2/authorize?"+query.Encode(), "", nil)
		if rec.Code != http.StatusSeeOther {
			t.Fatal(rec.Code, rec.Body)
		}
		tf.page = rec.Header().Get("Location")
		w.samlSignIn(tf, "corp", "alice", alice())
		rec = tf.approve()
		callback, err := url.Parse(rec.Header().Get("Location"))
		if rec.Code != http.StatusSeeOther || err != nil || callback.Query().Get("code") == "" {
			t.Fatal("callback", rec.Code, rec.Header())
		}
		form := url.Values{
			"grant_type": {"authorization_code"}, "client_id": {"terraform-cli"}, "code": {callback.Query().Get("code")},
			"redirect_uri": {"http://localhost:10000/login"}, "code_verifier": {"dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"},
		}.Encode()
		form1 := w.call(http.MethodPost, "/artifactory/api/oauth2/token", form, map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
		var issued struct {
			AccessToken string `json:"access_token"`
		}
		if form1.Code != http.StatusOK || json.Unmarshal(form1.Body.Bytes(), &issued) != nil || issued.AccessToken == "" {
			t.Fatal("token", form1.Code, form1.Body)
		}
		if rec := w.call(http.MethodGet, "/artifactory/libs-local/ops/read.txt", "", bearerAuth(issued.AccessToken)); rec.Code != http.StatusOK {
			t.Fatal("Terraform token read", rec.Code)
		}
		reused := w.call(http.MethodPost, "/artifactory/api/oauth2/token", form, map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
		if reused.Code != http.StatusBadRequest || !strings.Contains(reused.Body.String(), "invalid_grant") {
			t.Fatal("a reused code", reused.Code, reused.Body)
		}

		transient := w.plan("corp")
		transient.AutoUserCreation = false
		w.put(transient)
		w.trust("corp")
		bob := alice()
		bob.NameID = "bob"
		tb := w.browser()
		if rec := w.acs(tb, "corp", w.samlChoose(tb, "corp", bob)); rec.Code != http.StatusSeeOther {
			t.Fatal("transient ACS", rec.Code, rec.Body)
		}
		if page := tb.finish(); page.Code != http.StatusBadRequest || !strings.Contains(page.Body.String(), "not stored in artifactweave") ||
			strings.Contains(page.Body.String(), "Approve") {
			t.Fatal("a transient user was offered approval", page.Code, page.Body)
		}
		w.noUser("bob")
	})
}

// TestAccSAMLLoginRefusals: each of QUA-01's faults, a misdirected and a
// transient-NameID Response is refused with no user and no membership
// stored; the valid control signs in; an unsolicited Response answers 303
// to the approval page.
func TestAccSAMLLoginRefusals(t *testing.T) {
	eachBackend(t, func(t *testing.T, backend string) {
		w := newSAMLWorld(t, backend)
		w.create(w.plan("corp"))
		// List a second ACS in the IdP's copy of the SP metadata, so the IdP
		// addresses a misdirected Response, signed and otherwise valid.
		doc := etree.NewDocument()
		if err := doc.ReadFromBytes(w.trust("corp")); err != nil {
			t.Fatal(err)
		}
		acs := doc.FindElement("//SPSSODescriptor").CreateElement("md:AssertionConsumerService")
		acs.CreateAttr("Binding", "urn:oasis:names:tc:SAML:2.0:bindings:HTTP-POST")
		acs.CreateAttr("Location", nativeOrigin+samlACS+"other")
		acs.CreateAttr("index", "9")
		other, err := doc.WriteToBytes()
		if err != nil {
			t.Fatal(err)
		}
		if err := w.idp.Primary.Trust(other); err != nil {
			t.Fatal(err)
		}
		type refusal struct {
			name string
			id   accesstest.SAMLIdentity
		}
		var cases []refusal
		for i, f := range accesstest.SAMLFaults {
			id := alice()
			id.NameID = "faulty-" + string(rune('a'+i))
			id.Faults = []accesstest.SAMLFault{f}
			cases = append(cases, refusal{string(f), id})
		}
		misdirected := alice()
		misdirected.NameID, misdirected.ACS = "misdirected", nativeOrigin+samlACS+"other"
		transient := alice()
		transient.NameID, transient.Format = "transient", "urn:oasis:names:tc:SAML:2.0:nameid-format:transient"
		cases = append(cases, refusal{"wrong-destination", misdirected}, refusal{"transient-name-id", transient})

		w.samlSignIn(w.browser(), "corp", "alice", alice())
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				if c.id.Faults != nil && c.id.Faults[0] == accesstest.FaultSAMLReplay {
					// The replay reuses the last answered assertion's ID,
					// which must be one the server accepted.
					w.samlSignIn(w.browser(), "corp", "alice", alice())
				}
				b := w.browser()
				a := w.samlChoose(b, "corp", c.id)
				if rec := w.acs(b, "corp", a); rec.Code != http.StatusUnauthorized {
					t.Fatal(c.name, "accepted", rec.Code, rec.Header(), rec.Body)
				}
				name := c.id.NameID
				if c.id.Faults != nil && c.id.Faults[0] == accesstest.FaultSAMLReplay {
					name = "alice"
				}
				if name != "alice" {
					w.noUser(name)
				}
				if owned, _ := w.rt.Store.ExternalMemberships().Owned(t.Context(), "saml:corp", name); name != "alice" && len(owned) != 0 {
					t.Fatal("membership stored", owned)
				}
			})
		}
		unsolicited, err := w.idp.Primary.Unsolicited(t.Context(), nativeOrigin, alice())
		if err != nil {
			t.Fatal(err)
		}
		if rec := w.acs(w.browser(), "corp", unsolicited); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != nativeOrigin+"/ui/native-login" {
			t.Fatal("unsolicited", rec.Code, rec.Header())
		}
	})
}

// TestAccSAMLLoginKeys: the encryption key is published only for an
// encrypted setting; saml_general holds no PEM key and the sealed key's
// text is in no answer, no export and no log line; certificateIsPresent
// reads true; the certificate is the same across reads and a restart.
func TestAccSAMLLoginKeys(t *testing.T) {
	eachBackend(t, func(t *testing.T, backend string) {
		w := newSAMLWorld(t, backend)
		ctx := t.Context()
		p := w.plan("corp")
		w.create(p)
		md := w.call(http.MethodGet, samlMetadata+"corp", "", nil).Body.String()
		if strings.Contains(md, `use="encryption"`) || !strings.Contains(md, `use="signing"`) {
			t.Fatal("unencrypted metadata", md)
		}
		p.UseEncryptedAssertion = true
		w.put(p)
		encrypted := w.call(http.MethodGet, samlMetadata+"corp", "", nil).Body.String()
		if !strings.Contains(encrypted, `use="encryption"`) {
			t.Fatal("encrypted metadata has no encryption key", encrypted)
		}
		w.trust("corp")
		w.samlSignIn(w.browser(), "corp", "alice", alice())
		var general struct {
			CertificateIsPresent bool `json:"certificateIsPresent"`
		}
		if err := json.Unmarshal(
			[]byte(ldapCall(t, w.h, http.MethodGet, samlPath+"/general_settings", w.admin, "", http.StatusOK)),
			&general,
		); err != nil ||
			!general.CertificateIsPresent {
			t.Fatal("certificateIsPresent", general, err)
		}
		d, err := w.rt.Store.Configs().Get(ctx, configdoc.ConfigSAMLGeneral, "general")
		if err != nil {
			t.Fatal(err)
		}
		key := d.Secrets["sp_private_key"]
		if key == "" || strings.Contains(string(d.Document), "PRIVATE KEY") || strings.Contains(string(d.Document), key) {
			t.Fatal("the key is not only a sealed secret", string(d.Document))
		}
		answers := []string{
			md, encrypted,
			ldapCall(t, w.h, http.MethodGet, samlPath, w.admin, "", http.StatusOK),
			ldapCall(t, w.h, http.MethodGet, samlPath+"/corp", w.admin, "", http.StatusOK),
			ldapCall(t, w.h, http.MethodGet, samlPath+"/general_settings", w.admin, "", http.StatusOK),
			ldapCall(t, w.h, http.MethodGet, "/artifactory/api/system/configuration", w.admin, "", http.StatusOK),
		}
		for i, a := range answers {
			if strings.Contains(a, key) || strings.Contains(a, "PRIVATE KEY") {
				t.Fatalf("answer %d carries the key", i)
			}
		}
		w.restart(nil)
		again := w.call(http.MethodGet, samlMetadata+"corp", "", nil).Body.String()
		if again != encrypted {
			t.Fatal("the metadata changed across a restart")
		}
		if log := w.log.String(); log == "" || strings.Contains(log, key) || strings.Contains(log, "PRIVATE KEY") {
			t.Fatal("the log carries the key, or nothing was logged")
		}
	})
}

// TestAccSAMLLoginSessionFollowsSettings: a session from one revision is
// refused after a PUT, enable_integration:false, DELETE, general
// enable:false and a restart with native login off; the ACS answers 404
// while the setting is disabled.
func TestAccSAMLLoginSessionFollowsSettings(t *testing.T) {
	eachBackend(t, func(t *testing.T, backend string) {
		w := newSAMLWorld(t, backend)
		p := w.plan("corp")
		w.create(p)
		w.trust("corp")
		session := func() *ssoBrowser {
			t.Helper()
			b := w.browser()
			w.samlSignIn(b, "corp", "alice", alice())
			if !w.approves(b) {
				t.Fatal("a fresh session opens no approval")
			}
			return b
		}
		ended := func(what string, b *ssoBrowser) {
			t.Helper()
			if w.approves(b) {
				t.Fatalf("%s: the session still approves", what)
			}
		}
		b := session()
		p.EmailAttribute = "email"
		w.put(p)
		ended("PUT", b)

		b = session()
		p.EnableIntegration = false
		w.put(p)
		ended("enable_integration:false", b)
		if rec := w.call(
			http.MethodPost,
			samlACS+"corp",
			"SAMLResponse=x",
			map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
		); rec.Code != http.StatusNotFound {
			t.Fatal("disabled ACS", rec.Code)
		}
		p.EnableIntegration = true
		w.put(p)

		b = session()
		ldapCall(t, w.h, http.MethodPut, samlPath+"/general_settings", w.admin, `{"enable":false}`, http.StatusNoContent)
		ended("general enable:false", b)
		if rec := w.call(http.MethodGet, samlMetadata+"corp", "", nil); rec.Code != http.StatusNotFound {
			t.Fatal("metadata under the general switch off", rec.Code)
		}
		ldapCall(t, w.h, http.MethodPut, samlPath+"/general_settings", w.admin, `{"enable":true}`, http.StatusNoContent)

		b = session()
		ldapCall(t, w.h, http.MethodDelete, samlPath+"/corp", w.admin, "", http.StatusNoContent)
		ended("DELETE", b)
		if rec := w.call(
			http.MethodPost,
			samlACS+"corp",
			"SAMLResponse=x",
			map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
		); rec.Code != http.StatusNotFound {
			t.Fatal("deleted ACS", rec.Code)
		}

		w.create(p)
		w.trust("corp")
		session()
		w.restart(func(c *config.Config) { c.NativeLogin.Enabled = false })
		if w.enabled() {
			t.Fatal("counted while native login is off")
		}
		// Unmounted: an anonymous caller meets authentication (401) first,
		// as on any unknown path, and an authenticated one 404.
		if rec := w.call(http.MethodGet, samlMetadata+"corp", "", w.admin); rec.Code != http.StatusNotFound {
			t.Fatal("metadata while native login is off", rec.Code)
		}
		if rec := w.call(http.MethodPost, samlACS+"corp", "SAMLResponse=x", map[string]string{
			"Content-Type": "application/x-www-form-urlencoded", "Authorization": w.admin["Authorization"],
		}); rec.Code != http.StatusNotFound {
			t.Fatal("ACS while native login is off", rec.Code)
		}
	})
}

// TestAccSAMLLoginInternalPasswordDefault: the first enabled setting writes
// a never-written internal-password switch off; an administrator's true is
// kept, and admin's Basic login answers 200; with an LDAP connection still
// enabled, deleting the last SAML setting keeps the switch off, and with
// that connection deleted too the next login finds it on. The admin token
// answers 200 throughout.
func TestAccSAMLLoginInternalPasswordDefault(t *testing.T) {
	eachBackend(t, func(t *testing.T, backend string) {
		w := newSAMLWorld(t, backend)
		ctx := t.Context()
		token := w.admin
		password := basic("admin", "pw")
		stored := func() (bool, bool) {
			t.Helper()
			var on bool
			err := w.rt.Store.Settings().Get(ctx, platformsettings.SettingBasicAuthEnabled, &on)
			if errors.Is(err, kernel.ErrNotFound) {
				return false, false
			}
			if err != nil {
				t.Fatal(err)
			}
			return on, true
		}
		tokenWorks := func() {
			t.Helper()
			ldapCall(t, w.h, http.MethodGet, samlPath, token, "", http.StatusOK)
		}
		if _, set := stored(); set {
			t.Fatal("the switch is written before any setting")
		}
		w.create(w.plan("corp"))
		if on, set := stored(); !set || on {
			t.Fatal("the first enabled setting did not write the switch off", on, set)
		}
		tokenWorks()
		ldapCall(t, w.h, http.MethodPut, internalSwitch, token, `{"enabled":true}`, http.StatusOK)
		w.create(w.plan("second"))
		if on, _ := stored(); !on {
			t.Fatal("an administrator's true was overwritten")
		}
		w.wantBasic(password, http.StatusOK)
		ldapCall(t, w.h, http.MethodPut, internalSwitch, token, `{"enabled":false}`, http.StatusOK)

		ldapCall(t, w.h, http.MethodPost, "/access/api/v1/ldap/settings", token,
			`{"key":"corp","ldap_url":"ldaps://127.0.0.1:1/dc=example,dc=org","user_dn_pattern":"uid={0}","auto_create_user":true}`, http.StatusCreated)
		ldapCall(t, w.h, http.MethodDelete, samlPath+"/corp", token, "", http.StatusNoContent)
		ldapCall(t, w.h, http.MethodDelete, samlPath+"/second", token, "", http.StatusNoContent)
		w.wantBasic(password, http.StatusUnauthorized)
		if on, _ := stored(); on {
			t.Fatal("the switch went on while LDAP is enabled")
		}
		ldapCall(t, w.h, http.MethodDelete, "/access/api/v1/ldap/settings/corp", token, "", http.StatusNoContent)
		w.wantBasic(password, http.StatusOK)
		if on, _ := stored(); !on {
			t.Fatal("the last provider gone did not write the switch on")
		}
		tokenWorks()
	})
}

// wantBasic checks admin's internal-password Basic login.
func (w *samlWorld) wantBasic(password map[string]string, want int) {
	w.t.Helper()
	if rec := w.call(http.MethodGet, "/artifactory/api/repositories", "", password); rec.Code != want {
		w.t.Fatalf("admin's Basic login: %d, want %d", rec.Code, want)
	}
}

// TestAccSAMLLoginSignOut: action=logout of a SAML-bound approval answers
// 303 to logout_url with {baseUrl} replaced, and the session no longer
// opens an approval.
func TestAccSAMLLoginSignOut(t *testing.T) {
	eachBackend(t, func(t *testing.T, backend string) {
		w := newSAMLWorld(t, backend)
		for _, c := range []struct{ logout, want string }{
			{"https://logout.idp.example/slo", "https://logout.idp.example/slo"},
			{"{baseUrl}/ui/native-login/signed-out", nativeOrigin + "/ui/native-login/signed-out"},
		} {
			p := w.plan("corp")
			p.LogoutURL = c.logout
			w.create(p)
			w.trust("corp")
			b := w.browser()
			w.samlSignIn(b, "corp", "alice", alice())
			if !w.approves(b) {
				t.Fatal("a fresh session opens no approval")
			}
			rec := b.post(b.action, url.Values{"action": {"logout"}})
			if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != c.want {
				t.Fatal("sign-out", c.logout, rec.Code, rec.Header())
			}
			if w.approves(b) {
				t.Fatal("the ended session still approves")
			}
			ldapCall(t, w.h, http.MethodDelete, samlPath+"/corp", w.admin, "", http.StatusNoContent)
		}
	})
}

// TestAccSAMLLoginAutoRedirect: with one enabled SAML setting whose
// auto_redirect is true, the approval page sends the browser straight to
// its IdP, and the sign-in completes there (owner decision 31). Once a
// second setting is enabled the page lists both; with the flag off it
// lists the one.
func TestAccSAMLLoginAutoRedirect(t *testing.T) {
	eachBackend(t, func(t *testing.T, backend string) {
		w := newSAMLWorld(t, backend)
		p := w.plan("corp")
		p.AutoRedirect = true
		w.create(p)
		w.trust("corp")
		var got providerSAML
		if err := json.Unmarshal([]byte(ldapCall(t, w.h, http.MethodGet, samlPath+"/corp", w.admin, "", http.StatusOK)), &got); err != nil || !got.AutoRedirect {
			t.Fatal("auto_redirect not stored", got, err)
		}
		b := w.browser()
		page := b.do(http.MethodGet, b.page, "", nil)
		target := page.Header().Get("Location")
		if page.Code != http.StatusSeeOther || !strings.HasPrefix(target, w.idp.Primary.SSOURL()+"?") {
			t.Fatal("auto_redirect did not redirect", page.Code, page.Header(), page.Body)
		}
		w.idp.Primary.Queue(alice())
		a, err := w.idp.Primary.SignIn(t.Context(), w.client, target)
		if err != nil {
			t.Fatal("IdP", err)
		}
		if rec := w.acs(b, "corp", a); rec.Code != http.StatusSeeOther {
			t.Fatal("ACS", rec.Code, rec.Body)
		}
		if done := b.finish(); done.Code != http.StatusOK || !strings.Contains(done.Body.String(), "Signed in as alice via corp") {
			t.Fatal("completion", done.Code, done.Body)
		}

		lists := func(what string, names ...string) {
			t.Helper()
			nb := w.browser()
			page := nb.do(http.MethodGet, nb.page, "", nil)
			if page.Code != http.StatusOK || page.Header().Get("Location") != "" {
				t.Fatal(what, "redirected", page.Code, page.Header())
			}
			for _, n := range names {
				if !strings.Contains(page.Body.String(), "Sign in with "+n) {
					t.Fatal(what, "does not list", n, page.Body)
				}
			}
		}
		w.create(w.plan("second"))
		lists("two settings", "corp", "second")
		ldapCall(t, w.h, http.MethodDelete, samlPath+"/second", w.admin, "", http.StatusNoContent)
		p.AutoRedirect = false
		w.put(p)
		lists("flag off", "corp")
	})
}

// narrowed returns the SAML providers with Origins missing login_url's.
type narrowed struct{ nativeloginhttp.Provider }

func (n narrowed) Origins(ctx context.Context) []string {
	var out []string
	for _, o := range n.Provider.Origins(ctx) {
		if !strings.HasPrefix(o, "https://127.0.0.1") {
			out = append(out, o)
		}
	}
	return out
}

// TestAccSAMLLoginOriginsEnforced: a provider whose Origins omit
// login_url's origin is refused at action=sso with 400, no Location and no
// request at the IdP; with the real provider, the page's form-action lists
// login_url's origin.
func TestAccSAMLLoginOriginsEnforced(t *testing.T) {
	eachBackend(t, func(t *testing.T, backend string) {
		w := newSAMLWorld(t, backend)
		w.create(w.plan("corp"))
		b := w.browser()
		page := b.open()
		login, _ := url.Parse(w.idp.Primary.SSOURL())
		if csp := page.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "form-action") || !strings.Contains(csp, login.Scheme+"://"+login.Host) {
			t.Fatal("form-action lacks login_url's origin", csp)
		}
		w.wrap = func(src nativeloginhttp.Source) nativeloginhttp.Source {
			return func(ctx context.Context) []nativeloginhttp.Provider {
				var out []nativeloginhttp.Provider
				for _, p := range src(ctx) {
					out = append(out, narrowed{p})
				}
				return out
			}
		}
		w.restart(nil)
		before := len(w.idp.Primary.Requests())
		nb := w.browser()
		nb.open()
		rec := nb.post(nb.page, url.Values{"action": {"sso"}, "provider": {"saml:corp"}})
		if rec.Code != http.StatusBadRequest || rec.Header().Get("Location") != "" {
			t.Fatal("a redirect outside Origins", rec.Code, rec.Header())
		}
		if len(w.idp.Primary.Requests()) != before {
			t.Fatal("the IdP was asked")
		}
	})
}

// TestAccSAMLLoginLDAPGroups: a setting's ldap_group_settings adds the
// groups the directory finds for the signed-in user, beside the asserted
// ones. A second group setting, over a connection to a closed loopback
// port, is skipped with a warning and the sign-in still succeeds, so no
// container has to stop mid-test.
func TestAccSAMLLoginLDAPGroups(t *testing.T) {
	ep := containertest.OpenLDAP(t)
	accesstest.SeedDirectory(t, ep)
	accesstest.SeedDirectoryGroups(t, ep)
	eachBackend(t, func(t *testing.T, backend string) {
		w := newSAMLWorld(t, backend, func(w *samlWorld) { w.ldapCA = ep.CA })
		ctx := t.Context()
		ldapCall(t, w.h, http.MethodPost, "/access/api/v1/ldap/settings", w.admin,
			ldapBody(ep, "corp", ep.TLSURL(ep.BaseDN), nil), http.StatusCreated)
		ldapCall(t, w.h, http.MethodPost, "/access/api/v1/ldap/settings", w.admin,
			ldapBody(ep, "closed", "ldaps://127.0.0.1:1/"+ep.BaseDN, nil), http.StatusCreated)
		ldapCall(t, w.h, http.MethodPost, ldapGroups, w.admin, staticGroups, http.StatusCreated)
		down := strings.Replace(strings.Replace(staticGroups, `"corp-groups"`, `"closed-groups"`, 1), `"enabled_ldap":"corp"`, `"enabled_ldap":"closed"`, 1)
		ldapCall(t, w.h, http.MethodPost, ldapGroups, w.admin, down, http.StatusCreated)
		if err := w.rt.Store.Groups().Create(ctx, accesstest.Group{Name: "developers", Realm: realmLDAP}); err != nil {
			t.Fatal(err)
		}
		p := w.plan("corp")
		p.LDAPGroupSettings = []string{"closed-groups", "corp-groups"}
		w.create(p)
		w.trust("corp")
		w.samlSignIn(w.browser(), "corp", "alice", alice())
		u, err := w.rt.Store.Users().Get(ctx, "alice")
		if err != nil || !slices.Contains(u.Groups, "developers") || !slices.Contains(u.Groups, "Ops") {
			t.Fatalf("published %+v %v", u, err)
		}
		owned, err := w.rt.Store.ExternalMemberships().Owned(ctx, "saml:corp", "alice")
		if err != nil || !slices.Equal(owned, []string{"Ops", "developers"}) {
			t.Fatal("provider-owned memberships", owned, err)
		}
		for _, want := range []string{`"msg":"saml: LDAP group search failed; skipped"`, `"ldap_group_setting":"closed-groups"`} {
			if !strings.Contains(w.log.String(), want) {
				t.Fatalf("log lacks %s:\n%s", want, w.log.String())
			}
		}
	})
}

// TestAccSAMLLoginLegacyACS: an IdP configured with 7.x's legacy ACS,
// /artifactory/ui/saml/loginResponse, is answered 307 to the setting's ACS,
// where the browser's repeated POST signs alice in; with no sign-in
// started, the legacy ACS sends the browser to the approval page.
func TestAccSAMLLoginLegacyACS(t *testing.T) {
	eachBackend(t, func(t *testing.T, backend string) {
		w := newSAMLWorld(t, backend)
		w.create(w.plan("corp"))
		w.trust("corp")
		b := w.browser()
		a := w.samlChoose(b, "corp", alice())
		form := map[string]string{"Content-Type": "application/x-www-form-urlencoded"}
		rec := b.do(http.MethodPost, samlLegacyACS, a.Form().Encode(), form)
		if rec.Code != http.StatusTemporaryRedirect || rec.Header().Get("Location") != nativeOrigin+samlACS+"corp" {
			t.Fatal("legacy ACS", rec.Code, rec.Header(), rec.Body)
		}
		if rec := w.acs(b, "corp", a); rec.Code != http.StatusSeeOther || !strings.HasPrefix(b.complete, nativeOrigin+"/ui/native-login/sso/complete?c=") {
			t.Fatal("ACS after the 307", rec.Code, rec.Header(), rec.Body)
		}
		if page := b.finish(); page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "Signed in as alice via corp") {
			t.Fatal("completion", page.Code, page.Body)
		}
		if rec := w.browser().do(http.MethodPost, samlLegacyACS, a.Form().Encode(), form); rec.Code != http.StatusSeeOther ||
			rec.Header().Get("Location") != nativeOrigin+"/ui/native-login" {
			t.Fatal("legacy ACS without a sign-in", rec.Code, rec.Header())
		}
	})
}
