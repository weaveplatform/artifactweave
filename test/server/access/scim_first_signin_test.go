package access_test

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/crewjam/saml"
	"gopkg.in/yaml.v3"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/app"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/pkg/containertest"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

// The first sign-in of a user SCIM created (P22 owner decisions 47 and 52 to
// 55, research 45 SR-30 to SR-34). Every test runs the runtime as serve
// opens it, on SQLite and on PostgreSQL, creates its users through SCIM with
// a token scoped to the identities area, and sets scim.sign_in_provider on
// the world's configuration.

const (
	// firstUser is in the seeded directory and in the Crowd model, so all
	// five kinds can assert the one name.
	firstUser = "alice"
	// firstAssertedEmail and firstGitHubID are what the identity providers
	// assert beside the name. No log line may hold either.
	firstAssertedEmail = "asserted-by-the-idp@first-signin.example"
	firstGitHubID      = int64(915133742)
	firstCrowdPassword = "alice-first-sign-in-crowd-pw"
	// pendingRefusal is the warning research 45 SR-32 documents.
	pendingRefusal = "provisioned user refused before first sign-in"
)

// The five values of scim.sign_in_provider, one per kind, as SR-30 prints
// them.
const (
	firstSAML    = "saml:corp"
	firstOAuth   = "oauth:github"
	firstCrowd   = "crowd:default"
	firstHTTPSSO = "httpsso:default"
	firstLDAP    = "ldap"
)

// firstSignIn is a samlWorld with the other provider kinds a test asks for
// enabled beside it, and a provisioning client's token.
type firstSignIn struct {
	*samlWorld
	github *accesstest.OAuthProvider
	// oauthClient is the browser's client towards the GitHub model.
	oauthClient *http.Client
	crowd       *accesstest.Crowd
	// scim is the provisioning client: a token scoped system:identities:r,w,d.
	scim map[string]string
	// last is the answer to the last signIn, and signedIn the browser of
	// the last SAML or OAuth one, which holds its session and approval.
	last     *httptest.ResponseRecorder
	signedIn *ssoBrowser
	// What the identity providers assert beside the name at the next
	// signIn: the email, the SAML NameID format and the GitHub user id.
	email      string
	samlFormat saml.NameIDFormat
	githubID   int64
	// crowdBody is the Crowd settings as last written, so crowdFresh can
	// write them again.
	crowdBody map[string]any
}

// firstOptions is how newFirstSignInWith opens the world.
type firstOptions struct {
	// setting is scim.sign_in_provider, and kinds the provider kinds
	// enabled (the five values above).
	setting string
	kinds   []string
	// ep is the directory, needed only for firstLDAP.
	ep *containertest.LDAPEndpoint
	// noAutoCreate turns every enabled provider's auto-creation switch off.
	noAutoCreate bool
	// crowdOverride is Crowd's override_all_groups_upon_login.
	crowdOverride bool
	// wrapStore, when set, replaces the store the router is built over, for
	// a test that makes one of a write's store calls fail.
	wrapStore func(harness.Store) harness.Store
}

// newFirstSignIn opens the world with scim.sign_in_provider set to setting
// and each of kinds (the five values above) enabled. ep is the directory,
// needed only for firstLDAP.
func newFirstSignIn(t *testing.T, backend, setting string, ep *containertest.LDAPEndpoint, kinds ...string) *firstSignIn {
	t.Helper()
	return newFirstSignInWith(t, backend, firstOptions{setting: setting, ep: ep, kinds: kinds})
}

func newFirstSignInWith(t *testing.T, backend string, o firstOptions) *firstSignIn {
	t.Helper()
	setting, ep := o.setting, o.ep
	w := &firstSignIn{
		email: firstAssertedEmail, githubID: firstGitHubID,
		samlFormat: "urn:oasis:names:tc:SAML:1.1:nameid-format:unspecified",
	}
	has := func(kind string) bool { return slices.Contains(o.kinds, kind) }
	roots := x509.NewCertPool()
	if has(firstOAuth) {
		w.github = accesstest.StartGitHub(t)
		if !roots.AppendCertsFromPEM(w.github.CAPEM()) {
			t.Fatal("the GitHub model has no CA")
		}
		w.oauthClient = &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}}}
	}
	if has(firstCrowd) {
		w.crowd = accesstest.StartCrowd(t, accesstest.CrowdOptions{AppName: crowdAppName, AppPassword: crowdSecret})
		w.crowd.AddUser(firstUser, firstCrowdPassword, firstAssertedEmail, true)
	}
	w.samlWorld = newSAMLWorld(t, backend, func(s *samlWorld) {
		s.cfg.SCIM.SignInProvider = setting
		if has(firstHTTPSSO) {
			s.cfg.HTTPSSO.TrustedProxies = trustedProxies
		}
		if has(firstLDAP) {
			s.ldapCA = ep.CA
		}
		s.tuneOpts = func(o *app.RuntimeOptions) {
			o.OAuthRootCAs = roots
			if w.crowd != nil {
				o.CrowdRootCAs, o.CrowdTimeout = w.crowd.CertPool(), crowdTimeout
			}
		}
		s.tuneRouter = func(c *harness.Config) {
			c.HTTPSSO, c.HTTPSSOTrustedProxies = s.rt.HTTPSSO, s.cfg.HTTPSSO.ParsedTrustedProxies()
			if o.wrapStore != nil {
				c.Store = o.wrapStore(c.Store)
			}
		}
	})
	// A counted refusal would lock the user at the second attempt, so a
	// refusal that counts cannot pass for one that does not.
	w.adminCall(http.MethodPut, secLockPol, `{"enabled":true,"loginAttempts":2}`, http.StatusOK)
	w.adminCall(http.MethodPost, "/access/api/v2/users",
		`{"username":"provisioner","email":"provisioner@example.com","password":"Provisioner-pass-1"}`, http.StatusCreated)
	minted := decodeObject(t, w.adminCall(http.MethodPost, "/access/api/v1/tokens",
		`{"username":"provisioner","scope":"system:identities:r,w,d","expires_in":3600}`, http.StatusOK))
	secret, _ := minted["access_token"].(string)
	if secret == "" {
		t.Fatalf("no provisioning token: %v", minted)
	}
	w.scim = bearerAuth(secret)
	if has(firstSAML) {
		p := w.plan("corp")
		p.AutoUserCreation = !o.noAutoCreate
		w.create(p)
		w.trust("corp")
	}
	if has(firstOAuth) {
		w.github.Client(oauthLoginClient, oauthLoginSecret)
		doc, err := yaml.Marshal(map[string]any{"security": map[string]any{"oauthSettings": map[string]any{
			"enableIntegration": true, "persistUsers": !o.noAutoCreate, "allowUserToAccessProfile": false,
			"oauthProvidersSettings": map[string]any{"github": map[string]any{
				"enabled": true, "providerType": string(w.github.Kind()), "id": oauthLoginClient, "secret": oauthLoginSecret,
				"authUrl": w.github.AuthURL(), "tokenUrl": w.github.TokenURL(), "apiUrl": w.github.APIURL(),
			}},
		}}})
		if err != nil {
			t.Fatal(err)
		}
		w.oauth().patch(string(doc), http.StatusOK)
	}
	if has(firstCrowd) {
		w.crowdBody = map[string]any{
			"enable_integration": true, "server_url": w.crowd.URL(), "application_name": crowdAppName,
			"password": crowdSecret, "auto_user_creation": !o.noAutoCreate, "allow_user_to_access_profile": true,
			"override_all_groups_upon_login": o.crowdOverride,
		}
		w.crowdFresh()
	}
	if has(firstHTTPSSO) {
		body, _ := json.Marshal(map[string]any{"http_sso_proxied": true, "auto_create_user": !o.noAutoCreate})
		w.adminCall(http.MethodPut, httpSSOPath, string(body), http.StatusOK)
	}
	if has(firstLDAP) {
		w.adminCall(http.MethodPost, "/access/api/v1/ldap/settings", ldapBody(*ep, "corp", ep.TLSURL(ep.BaseDN), nil), http.StatusCreated)
	}
	return w
}

// crowdFresh writes the Crowd settings again. A settings write ends every
// remembered Crowd login, so the next sign-in asks Crowd and reads the
// groups it asserts now.
func (w *firstSignIn) crowdFresh() {
	w.t.Helper()
	body, err := json.Marshal(w.crowdBody)
	if err != nil {
		w.t.Fatal(err)
	}
	w.adminCall(http.MethodPut, crowdPath, string(body), http.StatusOK)
}

// adminCall sends a JSON request as the administrator's token.
func (w *firstSignIn) adminCall(method, path, body string, want int) string {
	w.t.Helper()
	headers := map[string]string{"Content-Type": "application/json"}
	for k, v := range w.admin {
		headers[k] = v
	}
	return ldapCall(w.t, w.h, method, path, headers, body, want)
}

// oauth is the OAuth sign-in helpers over the router as it is now.
func (w *firstSignIn) oauth() *oauthLoginWorld {
	return &oauthLoginWorld{baselineWorld: baselineWorld{t: w.t, h: w.h, admin: w.admin}, idp: w.oauthClient}
}

// provision creates name through SCIM, as a provisioning client does, and
// returns the stored user.
func (w *firstSignIn) provision(name string) accesstest.User {
	w.t.Helper()
	got := scimOK(w.t, w.h, http.MethodPost, scimUsers, w.scim, scimUserBody(name, name+"@scim.example"), http.StatusCreated)
	if got["id"] != name || got["active"] != true {
		w.t.Fatalf("SCIM created %v", got)
	}
	return w.stored(name)
}

func (w *firstSignIn) stored(name string) accesstest.User {
	w.t.Helper()
	u, err := w.rt.Store.Users().Get(w.t.Context(), name)
	if err != nil {
		w.t.Fatalf("stored %s: %v", name, err)
	}
	return u
}

// subject is the subject bound for name under provider, or "".
func (w *firstSignIn) subject(provider, name string) string {
	w.t.Helper()
	s, err := w.rt.Store.ExternalSubjects().Subject(w.t.Context(), provider, name)
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		w.t.Fatalf("subject of %s under %s: %v", name, provider, err)
	}
	return s
}

// signIn signs name in through the provider value names and reports whether
// it was accepted. A refusal is the answer any sign-in refused at
// publication gets, so nothing tells a provisioned name from another
// refused one (research 44, XR-10): 401 for a password or a proxied header,
// and for a browser sign-in the approval page's 400 approval_unavailable,
// which an administrator's name asserted by a provider answers too. Any
// other answer fails the test. The answer is kept in w.last.
func (w *firstSignIn) signIn(value, name string) bool {
	w.t.Helper()
	browser := false
	switch value {
	case firstSAML:
		browser = true
		b := w.browser()
		a := w.samlChoose(b, "corp", accesstest.SAMLIdentity{
			NameID: name, Format: w.samlFormat, Attributes: map[string][]string{"mail": {w.email}},
		})
		w.signedIn, w.last = b, w.acs(b, "corp", a)
		if w.last.Code == http.StatusSeeOther {
			if page := b.finish(); page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "Signed in as "+name+" via corp") {
				w.t.Fatalf("SAML completion: %d %s", page.Code, page.Body)
			}
			return true
		}
	case firstOAuth:
		browser = true
		ow := w.oauth()
		w.github.Queue(accesstest.OAuthUser{Login: name, ID: w.githubID, Email: w.email})
		b := ow.browser()
		w.signedIn, w.last = b, ow.callback(b, w.github.SignIn, ow.choose(b, "github"))
		if w.last.Code == http.StatusSeeOther {
			if page := b.finish(); page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "Signed in as "+name+" via github") {
				w.t.Fatalf("OAuth completion: %d %s", page.Code, page.Body)
			}
			return true
		}
	case firstCrowd:
		w.last = do(w.t, w.h, http.MethodGet, "/artifactory/api/repositories", basic(name, firstCrowdPassword), "")
	case firstLDAP:
		w.last = do(w.t, w.h, http.MethodGet, "/artifactory/api/repositories", basic(name, accesstest.Alice.Password), "")
	case firstHTTPSSO:
		// The header counts only from a trusted TCP peer, which the
		// recorder's request names as a listener's connection would.
		w.last = w.proxied(name, "/artifactory/api/repositories")
	default:
		w.t.Fatalf("no sign-in path for %q", value)
	}
	switch {
	case !browser && w.last.Code == http.StatusOK:
		return true
	case !browser && w.last.Code == http.StatusUnauthorized:
		return false
	case browser && w.last.Code == http.StatusBadRequest && strings.TrimSpace(w.last.Body.String()) == `{"error":"approval_unavailable"}`:
		return false
	}
	w.t.Fatalf("sign-in through %s answered %d: %s", value, w.last.Code, w.last.Body)
	return false
}

// proxied sends a GET of path as HTTP SSO's trusted proxy does for name.
func (w *firstSignIn) proxied(name, path string) *httptest.ResponseRecorder {
	w.t.Helper()
	r := httptest.NewRequestWithContext(w.t.Context(), http.MethodGet, path, nil)
	r.RemoteAddr = trustedPeer.String() + ":40000"
	r.Header["REMOTE_USER"] = []string{name}
	rec := httptest.NewRecorder()
	w.h.ServeHTTP(rec, r)
	return rec
}

// untouched fails unless name is exactly as SCIM left it: pending, never
// logged in, no failure counted, not locked, and no subject bound.
func (w *firstSignIn) untouched(what, name string) {
	w.t.Helper()
	u := w.stored(name)
	if !u.SignInPending || !u.LastLoggedIn.IsZero() || u.FailedLogins != 0 || u.Status != accesstest.UserEnabled ||
		u.Email != name+"@scim.example" || u.Realm != "internal" {
		w.t.Fatalf("%s: the user changed: %+v", what, u)
	}
	for _, provider := range []string{firstSAML, firstOAuth, firstCrowd, firstHTTPSSO} {
		if s := w.subject(provider, name); s != "" {
			w.t.Fatalf("%s: a subject is bound under %s: %q", what, provider, s)
		}
	}
}

// pendingLine is one logged refusal.
type pendingLine struct {
	User       string `json:"user"`
	Provider   string `json:"provider"`
	Designated string `json:"designated"`
}

// refusals are the pendingRefusal warnings logged after offset bytes of the
// server log.
func (w *firstSignIn) refusals(offset int) []pendingLine {
	w.t.Helper()
	var out []pendingLine
	for _, line := range strings.Split(w.log.String()[offset:], "\n") {
		if !strings.Contains(line, pendingRefusal) {
			continue
		}
		var rec struct {
			Level string `json:"level"`
			Msg   string `json:"msg"`
			pendingLine
		}
		if err := json.Unmarshal([]byte(line), &rec); err != nil || rec.Msg != pendingRefusal || rec.Level != "WARN" {
			w.t.Fatalf("log line %s: %v", line, err)
		}
		out = append(out, rec.pendingLine)
	}
	return out
}

// refused signs name in through value, which must refuse it with exactly
// one warning naming the user, the provider and designated, and store
// nothing.
func (w *firstSignIn) refused(value, name, designated string) {
	w.t.Helper()
	mark := len(w.log.String())
	if w.signIn(value, name) {
		w.t.Fatalf("%s signed the pending user %s in", value, name)
	}
	w.untouched("refused through "+value, name)
	want := []pendingLine{{User: name, Provider: value, Designated: designated}}
	if got := w.refusals(mark); !slices.Equal(got, want) {
		w.t.Fatalf("refusal through %s logged %+v, want %+v", value, got, want)
	}
}

// noAssertionInLog fails if any log line holds what an identity provider
// asserted beside the name.
func (w *firstSignIn) noAssertionInLog() {
	w.t.Helper()
	log := w.log.String()
	for _, secret := range []string{firstAssertedEmail, "915133742", firstCrowdPassword, accesstest.Alice.Password} {
		if i := strings.Index(log, secret); i >= 0 {
			start := strings.LastIndex(log[:i], "\n") + 1
			end := i + strings.Index(log[i:]+"\n", "\n")
			w.t.Fatalf("the log holds %q: %s", secret, log[start:end])
		}
	}
}

// TestAccSCIMCreateMarksPending: a user created through SCIM is stored
// pending; one created through the Access API or the legacy API is not, and
// no response of the three APIs shows the mark (SR-31).
func TestAccSCIMCreateMarksPending(t *testing.T) {
	eachBackend(t, func(t *testing.T, backend string) {
		w := newFirstSignIn(t, backend, "", nil)
		if u := w.provision("scim-made"); !u.SignInPending || len(u.PasswordHash) != 0 || !u.InternalPasswordDisabled {
			t.Fatalf("a SCIM-created user is stored %+v", u)
		}
		w.adminCall(http.MethodPost, "/access/api/v2/users",
			`{"username":"access-made","email":"access@example.com","internal_password_disabled":true}`, http.StatusCreated)
		w.adminCall(http.MethodPut, secUsers+"/legacy-made",
			`{"name":"legacy-made","email":"legacy@example.com","internalPasswordDisabled":true}`, http.StatusCreated)
		for _, name := range []string{"access-made", "legacy-made", "provisioner", "admin"} {
			if w.stored(name).SignInPending {
				t.Errorf("%s is pending", name)
			}
		}
		for what, body := range map[string]string{
			"SCIM read":   ldapCall(t, w.h, http.MethodGet, scimUsers+"/scim-made", w.scim, "", http.StatusOK),
			"SCIM list":   ldapCall(t, w.h, http.MethodGet, scimUsers, w.scim, "", http.StatusOK),
			"Access read": w.adminCall(http.MethodGet, "/access/api/v2/users/scim-made", "", http.StatusOK),
			"legacy read": w.adminCall(http.MethodGet, secUsers+"/scim-made", "", http.StatusOK),
		} {
			if low := strings.ToLower(body); strings.Contains(low, "pending") || strings.Contains(low, "sign_in") || strings.Contains(low, "signin") {
				t.Errorf("%s shows the mark: %s", what, body)
			}
		}
	})
}

// TestAccSCIMFirstSignInDesignatedOnly: with the SAML setting designated
// and a GitHub OAuth provider also enabled, OAuth cannot claim the
// provisioned user; SAML signs it in and binds its subject; afterwards OAuth
// links it under P21's rules.
func TestAccSCIMFirstSignInDesignatedOnly(t *testing.T) {
	eachBackend(t, func(t *testing.T, backend string) {
		w := newFirstSignIn(t, backend, firstSAML, nil, firstSAML, firstOAuth)
		w.provision(firstUser)
		w.refused(firstOAuth, firstUser, firstSAML)
		w.refused(firstOAuth, firstUser, firstSAML)
		// The browser cannot tell the provisioned name from another the
		// server refuses to link: an administrator's answers the same.
		pending := w.last
		if w.signIn(firstOAuth, "admin") {
			t.Fatal("OAuth signed the administrator in")
		}
		if w.last.Code != pending.Code || w.last.Body.String() != pending.Body.String() ||
			w.last.Header().Get("Content-Type") != pending.Header().Get("Content-Type") {
			t.Fatalf("a pending user's refusal (%d %s) differs from an administrator's (%d %s)",
				pending.Code, pending.Body, w.last.Code, w.last.Body)
		}
		mark := len(w.log.String())
		if !w.signIn(firstSAML, firstUser) {
			t.Fatal("the designated provider refused the provisioned user")
		}
		u := w.stored(firstUser)
		if u.SignInPending || u.LastLoggedIn.IsZero() || u.Realm != "internal" || len(u.PasswordHash) != 0 {
			t.Fatalf("after the first sign-in: %+v", u)
		}
		if w.subject(firstSAML, firstUser) == "" || w.subject(firstOAuth, firstUser) != "" {
			t.Fatalf("subjects after the first sign-in: saml %q, oauth %q", w.subject(firstSAML, firstUser), w.subject(firstOAuth, firstUser))
		}
		if got := w.refusals(mark); len(got) != 0 {
			t.Fatalf("the designated sign-in logged %+v", got)
		}
		t.Run("then-other-provider", func(t *testing.T) {
			outer := w.t
			w.t = t
			defer func() { w.t = outer }()
			mark := len(w.log.String())
			if !w.signIn(firstOAuth, firstUser) {
				t.Fatal("OAuth refused a user who has signed in")
			}
			if w.subject(firstOAuth, firstUser) == "" || w.stored(firstUser).SignInPending {
				t.Fatalf("after the OAuth sign-in: subject %q, %+v", w.subject(firstOAuth, firstUser), w.stored(firstUser))
			}
			if got := w.refusals(mark); len(got) != 0 {
				t.Fatalf("a sign-in after the first logged %+v", got)
			}
		})
		w.noAssertionInLog()
	})
}

// TestAccSCIMFirstSignInUnset: while scim.sign_in_provider is unset no
// provider signs a provisioned user in. Each refusal counts no failure,
// stores nothing and logs exactly one warning with the user and the
// provider, and no line holds what the provider asserted (SR-32).
func TestAccSCIMFirstSignInUnset(t *testing.T) {
	ep := containertest.OpenLDAP(t)
	accesstest.SeedDirectory(t, ep)
	eachBackend(t, func(t *testing.T, backend string) {
		all := []string{firstSAML, firstOAuth, firstCrowd, firstHTTPSSO, firstLDAP}
		w := newFirstSignIn(t, backend, "", &ep, all...)
		w.provision(firstUser)
		start := len(w.log.String())
		for range 2 {
			for _, value := range all {
				w.refused(value, firstUser, "")
			}
		}
		// Ten refusals, with the lock policy at two attempts.
		if got := w.refusals(start); len(got) != 2*len(all) {
			t.Fatalf("%d warnings for %d refusals: %+v", len(got), 2*len(all), got)
		}
		if u := w.stored(firstUser); u.FailedLogins != 0 || u.Status != accesstest.UserEnabled {
			t.Fatalf("the refusals counted: %+v", u)
		}
		w.noAssertionInLog()
		// The gate is the sign-in's alone: a token an administrator mints
		// for the pending user works (SR-33), and leaves it pending.
		minted := decodeObject(t, w.adminCall(http.MethodPost, "/access/api/v1/tokens",
			`{"username":"`+firstUser+`","scope":"applied-permissions/user","expires_in":3600}`, http.StatusOK))
		secret, _ := minted["access_token"].(string)
		if rec := do(t, w.h, http.MethodGet, "/artifactory/api/repositories", bearerAuth(secret), ""); rec.Code != http.StatusOK {
			t.Fatalf("an administrator's token for the pending user: %d %s", rec.Code, rec.Body)
		}
		w.untouched("after a minted token", firstUser)
	})
}

// TestAccSCIMFirstSignInEachKind: each of the five values lets its provider,
// and no other, sign a provisioned user in, after which the user is no
// longer pending (SR-30).
func TestAccSCIMFirstSignInEachKind(t *testing.T) {
	ep := containertest.OpenLDAP(t)
	accesstest.SeedDirectory(t, ep)
	eachBackend(t, func(t *testing.T, backend string) {
		for name, value := range map[string]string{
			"saml": firstSAML, "oauth": firstOAuth, "crowd": firstCrowd, "httpsso": firstHTTPSSO, "ldap": firstLDAP,
		} {
			t.Run(name, func(t *testing.T) {
				other := firstSAML
				if value == firstSAML {
					other = firstOAuth
				}
				w := newFirstSignIn(t, backend, value, &ep, value, other)
				w.provision(firstUser)
				w.refused(other, firstUser, value)
				mark := len(w.log.String())
				if !w.signIn(value, firstUser) {
					t.Fatalf("%s is designated and refused the provisioned user", value)
				}
				u := w.stored(firstUser)
				if u.SignInPending || u.LastLoggedIn.IsZero() || u.FailedLogins != 0 || u.Realm != "internal" {
					t.Fatalf("after the first sign-in through %s: %+v", value, u)
				}
				if got := w.refusals(mark); len(got) != 0 {
					t.Fatalf("the designated sign-in logged %+v", got)
				}
				// The same provider signs the user in again, as any stored user.
				if !w.signIn(value, firstUser) {
					t.Fatalf("%s refused the user's second sign-in", value)
				}
				w.noAssertionInLog()
			})
		}
	})
}

// TestAccSCIMFirstSignInLeavesOthersAlone: a user an administrator created
// with internal_password_disabled on is no provisioned user. With the
// setting unset every provider links it, exactly as before the setting
// existed.
func TestAccSCIMFirstSignInLeavesOthersAlone(t *testing.T) {
	eachBackend(t, func(t *testing.T, backend string) {
		w := newFirstSignIn(t, backend, "", nil, firstSAML, firstOAuth)
		w.adminCall(http.MethodPost, "/access/api/v2/users",
			`{"username":"`+firstUser+`","email":"alice@admin.example","internal_password_disabled":true}`, http.StatusCreated)
		if u := w.stored(firstUser); u.SignInPending || len(u.PasswordHash) != 0 || !u.InternalPasswordDisabled {
			t.Fatalf("an administrator-created user is stored %+v", u)
		}
		for _, value := range []string{firstSAML, firstOAuth} {
			if !w.signIn(value, firstUser) {
				t.Fatalf("%s refused an administrator-created user", value)
			}
			if w.subject(value, firstUser) == "" {
				t.Fatalf("%s bound no subject", value)
			}
		}
		if u := w.stored(firstUser); u.SignInPending || u.LastLoggedIn.IsZero() || u.Realm != "internal" || u.FailedLogins != 0 {
			t.Fatalf("after both sign-ins: %+v", u)
		}
		if got := w.refusals(0); len(got) != 0 {
			t.Fatalf("a user that is not pending logged %+v", got)
		}
	})
}

// TestAccSCIMPendingSurvivesWrites: no SCIM, Access or legacy write, whether
// it replaces or patches, clears the mark of a user who has not signed in or
// sets it on one who has (SR-31, owner decision 50).
func TestAccSCIMPendingSurvivesWrites(t *testing.T) {
	eachBackend(t, func(t *testing.T, backend string) {
		w := newFirstSignIn(t, backend, firstSAML, nil, firstSAML)
		w.provision("waiting")
		w.provision("signed")
		if !w.signIn(firstSAML, "signed") {
			t.Fatal("the designated provider refused the provisioned user")
		}
		want := map[string]bool{"waiting": true, "signed": false}
		scimPatchUser := func(name, ops string) {
			scimOK(t, w.h, http.MethodPatch, scimUsers+"/"+name, w.scim, scimPatch(ops), http.StatusOK)
		}
		writes := []struct {
			name string
			do   func(name string)
		}{
			{"SCIM PUT", func(name string) {
				scimOK(t, w.h, http.MethodPut, scimUsers+"/"+name, w.scim, scimUserBody(name, name+"@put.example"), http.StatusOK)
			}},
			{"SCIM PATCH of an attribute", func(name string) {
				scimPatchUser(name, `{"op":"replace","path":"emails[type eq \"work\"].value","value":"`+name+`@patch.example"}`)
			}},
			{"SCIM active false then true", func(name string) {
				scimPatchUser(name, `{"op":"replace","path":"active","value":false}`)
				if w.stored(name).Status != accesstest.UserDisabled {
					t.Fatalf("%s was not disabled", name)
				}
				scimPatchUser(name, `{"op":"replace","path":"active","value":true}`)
				if w.stored(name).Status != accesstest.UserEnabled {
					t.Fatalf("%s was not enabled again", name)
				}
			}},
			{"Access PATCH user", func(name string) {
				w.adminCall(http.MethodPatch, "/access/api/v2/users/"+name, `{"email":"`+name+`@access.example"}`, http.StatusOK)
			}},
			{"Access PATCH user groups", func(name string) {
				w.adminCall(http.MethodPatch, "/access/api/v2/users/"+name+"/groups", `{"add":["kept"]}`, http.StatusOK)
			}},
			{"legacy PUT (replace)", func(name string) {
				// 201 is the legacy PUT's answer for a replacement too. It
				// replaces the groups as well, and the browser sign-in at
				// the end needs the ones that show the user the repository.
				body, _ := json.Marshal(map[string]any{
					"name": name, "email": name + "@legacy-put.example", "internalPasswordDisabled": true, "groups": w.stored(name).Groups,
				})
				w.adminCall(http.MethodPut, secUsers+"/"+name, string(body), http.StatusCreated)
			}},
			{"legacy POST (update)", func(name string) {
				w.adminCall(http.MethodPost, secUsers+"/"+name, `{"email":"`+name+`@legacy-post.example"}`, http.StatusOK)
			}},
		}
		if len(writes) != 7 {
			t.Fatalf("%d writes, want the seven of the ticket", len(writes))
		}
		for _, write := range writes {
			for name, pending := range want {
				before := w.stored(name)
				write.do(name)
				after := w.stored(name)
				if after.SignInPending != pending {
					t.Fatalf("%s on %s: SignInPending = %v, want %v", write.name, name, after.SignInPending, pending)
				}
				// Each write did write: a no-op would prove nothing.
				if after.Email == before.Email && slices.Equal(after.Groups, before.Groups) && write.name != "SCIM active false then true" {
					t.Fatalf("%s on %s changed nothing", write.name, name)
				}
			}
		}
		// Still gated, and still linked: the writes moved neither user.
		if !w.signIn(firstSAML, "signed") {
			t.Fatal("the signed-in user is refused after the writes")
		}
		if !w.signIn(firstSAML, "waiting") || w.stored("waiting").SignInPending {
			t.Fatal("the designated provider no longer links the pending user after the writes")
		}
	})
}

// TestAccSCIMFirstSignInRecovery: an administrator moves one provisioned
// user to another provider by deleting it and creating it again through the
// Access API; the new user is not pending, the second provider links it,
// and SCIM goes on managing it (SR-33, owner decision 54).
func TestAccSCIMFirstSignInRecovery(t *testing.T) {
	eachBackend(t, func(t *testing.T, backend string) {
		w := newFirstSignIn(t, backend, firstSAML, nil, firstSAML, firstOAuth)
		w.provision(firstUser)
		w.refused(firstOAuth, firstUser, firstSAML)
		w.adminCall(http.MethodDelete, "/access/api/v2/users/"+firstUser, "", http.StatusNoContent)
		w.adminCall(http.MethodPost, "/access/api/v2/users",
			`{"username":"`+firstUser+`","email":"alice@recovered.example","internal_password_disabled":true}`, http.StatusCreated)
		if u := w.stored(firstUser); u.SignInPending || len(u.PasswordHash) != 0 {
			t.Fatalf("the re-created user is stored %+v", u)
		}
		mark := len(w.log.String())
		if !w.signIn(firstOAuth, firstUser) {
			t.Fatal("the second provider refused the re-created user")
		}
		if w.subject(firstOAuth, firstUser) == "" || len(w.refusals(mark)) != 0 {
			t.Fatalf("after the recovery: subject %q, refusals %+v", w.subject(firstOAuth, firstUser), w.refusals(mark))
		}
		// SCIM still manages it: a read, an update and a deactivation.
		if got := scimOK(t, w.h, http.MethodGet, scimUsers+"/"+url.PathEscape(firstUser), w.scim, "", http.StatusOK); got["active"] != true {
			t.Fatalf("SCIM reads the re-created user as %v", got)
		}
		scimOK(t, w.h, http.MethodPut, scimUsers+"/"+firstUser, w.scim, scimUserBody(firstUser, "alice@scim-again.example"), http.StatusOK)
		scimOK(t, w.h, http.MethodPatch, scimUsers+"/"+firstUser, w.scim, scimDeactivate, http.StatusOK)
		if u := w.stored(firstUser); u.Email != "alice@scim-again.example" || u.Status != accesstest.UserDisabled || u.SignInPending {
			t.Fatalf("after SCIM's writes: %+v", u)
		}
	})
}
