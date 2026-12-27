package access_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/platform/configdoc"
	"github.com/weaveplatform/artifactweave/pkg/containertest"
)

// The HTTP SSO login tests (HSSO-02) run a real router on a peerListener:
// trusted speaks from 192.0.2.10, inside the trusted prefix, and untrusted
// from 198.51.100.7. Each runs on SQLite and on PostgreSQL.

const trustedPrefix = "192.0.2.0/24"

// The realms, as the Access API answers them.
const (
	realmHTTPSSO  = "http-sso"
	realmLDAP     = "ldap"
	realmInternal = "internal"
)

var trustedProxies = []string{trustedPrefix}

func forBackends(t *testing.T, run func(t *testing.T, backend string)) {
	t.Helper()
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) { run(t, backend) })
	}
}

// headers builds a header set from name, value pairs, under the names as
// written, values of one name in order.
func headers(kv ...string) http.Header {
	h := http.Header{}
	for i := 0; i+1 < len(kv); i += 2 {
		h[kv[i]] = append(h[kv[i]], kv[i+1])
	}
	return h
}

func with(h http.Header, creds map[string]string) http.Header {
	out := h.Clone()
	for k, v := range creds {
		out.Set(k, v)
	}
	return out
}

// call sends method path as the administrator's token from the untrusted
// peer and fails unless it answers want.
func (w *proxyWorld) call(method, path, contentType, body string, want int) string {
	w.t.Helper()
	h := with(http.Header{}, w.adminToken)
	if contentType != "" {
		h.Set("Content-Type", contentType)
	}
	a := w.send(w.untrusted, method, path, h, body)
	if a.status != want {
		w.t.Fatalf("%s %s: %d, want %d: %s", method, path, a.status, want, a.body)
	}
	return a.body
}

func (w *proxyWorld) putSSO(body string, want int) string {
	w.t.Helper()
	return w.call(http.MethodPut, httpSSOPath, "application/json", body, want)
}

func (w *proxyWorld) patchSSO(yaml string, want int) string {
	w.t.Helper()
	return w.call(http.MethodPatch, descriptorPath, "application/yaml", "security:\n  httpSsoSettings:\n"+yaml, want)
}

// user reads name through the Access API; found is false for a 404.
func (w *proxyWorld) user(name string) (u struct {
	Realm  string   `json:"realm"`
	Groups []string `json:"groups"`
}, found bool,
) {
	w.t.Helper()
	a := w.send(w.untrusted, http.MethodGet, "/access/api/v2/users/"+name, with(http.Header{}, w.adminToken), "")
	if a.status == http.StatusNotFound {
		return u, false
	}
	if a.status != http.StatusOK {
		w.t.Fatalf("read user %s: %d %s", name, a.status, a.body)
	}
	if err := json.Unmarshal([]byte(a.body), &u); err != nil {
		w.t.Fatal(err)
	}
	return u, true
}

// internalSwitchOn reads the internal password switch with the token.
func (w *proxyWorld) internalSwitchOn() bool {
	w.t.Helper()
	var st struct{ Enabled *bool }
	if err := json.Unmarshal([]byte(w.call(http.MethodGet, internalSwitch, "", "", http.StatusOK)), &st); err != nil ||
		st.Enabled == nil {
		w.t.Fatalf("the internal password switch: %v %v", st.Enabled, err)
	}
	return *st.Enabled
}

func remoteUser(name string) http.Header { return headers("REMOTE_USER", name) }

// mustBe fails unless a answered want as the logged user who.
func mustBe(t *testing.T, a answer, want int, who, what string) {
	t.Helper()
	if a.status != want || a.user != who {
		t.Fatalf("%s: %d as %q, want %d as %q: %s", what, a.status, a.user, want, who, a.body)
	}
}

// TestAccHTTPSSOLogin: from a trusted peer with HTTP SSO on, REMOTE_USER
// signs in the user it names, created in the http-sso realm with
// auto_create_user on and transient with it off; a stored internal user of
// that name is signed in with its realm unchanged.
func TestAccHTTPSSOLogin(t *testing.T) {
	t.Run("auto_create", func(t *testing.T) {
		forBackends(t, func(t *testing.T, backend string) {
			w := newProxyWorld(t, backend, trustedProxies, nil)
			w.putSSO(`{"http_sso_proxied":true}`, http.StatusOK)
			mustBe(t, w.whoami(w.trusted, remoteUser("Alice")), http.StatusOK, "alice", "proxied Alice")
			if _, found := w.user("alice"); !found {
				t.Fatal("auto_create_user on stored no user")
			}
			mustBe(t, w.whoami(w.trusted, remoteUser("alice")), http.StatusOK, "alice", "proxied alice again")
		})
	})
	t.Run("transient", func(t *testing.T) {
		forBackends(t, func(t *testing.T, backend string) {
			w := newProxyWorld(t, backend, trustedProxies, nil)
			w.putSSO(`{"http_sso_proxied":true,"auto_create_user":false}`, http.StatusOK)
			mustBe(t, w.whoami(w.trusted, remoteUser("carol")), http.StatusOK, "carol", "a transient user")
			if _, found := w.user("carol"); found {
				t.Fatal("auto_create_user off stored the user")
			}
		})
	})
	t.Run("realm", func(t *testing.T) {
		forBackends(t, func(t *testing.T, backend string) {
			w := newProxyWorld(t, backend, trustedProxies, nil)
			if err := w.rt.Store.Users().Create(t.Context(), accesstest.User{Name: "bob", PasswordHash: cheapHash}); err != nil {
				t.Fatal(err)
			}
			w.putSSO(`{"http_sso_proxied":true}`, http.StatusOK)
			mustBe(t, w.whoami(w.trusted, remoteUser("dora")), http.StatusOK, "dora", "a new user")
			if u, _ := w.user("dora"); u.Realm != realmHTTPSSO {
				t.Fatalf("a created user's realm is %q, want %q", u.Realm, realmHTTPSSO)
			}
			// Linking is by name, and a stored non-administrator keeps its
			// realm (XR-04).
			mustBe(t, w.whoami(w.trusted, remoteUser("BOB")), http.StatusOK, "bob", "a stored internal user")
			if u, _ := w.user("bob"); u.Realm != "" && u.Realm != realmInternal {
				t.Fatalf("linking changed bob's realm to %q", u.Realm)
			}
		})
	})
}

// noRemoteUser fails if h carries a header that compares as REMOTE_USER:
// case-insensitively, with "-" and "_" alike.
func noRemoteUser(t *testing.T, h http.Header, where string) {
	t.Helper()
	for k := range h {
		if strings.ReplaceAll(strings.ToLower(k), "_", "-") == "remote-user" {
			t.Fatalf("%s saw %s: %v", where, k, h[k])
		}
	}
}

// TestAccHTTPSSOLoginSpoofing: the header signs nobody in from an untrusted
// peer in any spelling, nor with forwarded headers naming a trusted
// address, nor with HTTP SSO off, nor with no trusted proxy; the access log
// never names the asserted user, and a remote repository's upstream never
// receives the header.
func TestAccHTTPSSOLoginSpoofing(t *testing.T) {
	forBackends(t, func(t *testing.T, backend string) {
		w := newProxyWorld(t, backend, trustedProxies, nil)
		w.putSSO(`{"http_sso_proxied":true}`, http.StatusOK)
		for _, spelling := range []string{"REMOTE_USER", "Remote-User", "remote_user", "Remote_User"} {
			mustBe(t, w.whoami(w.untrusted, headers(spelling, "mallory")), http.StatusUnauthorized, "",
				"untrusted "+spelling)
		}
		mustBe(t, w.whoami(w.untrusted, headers("REMOTE_USER", "mallory", "X-Forwarded-For", trustedPeer.String(),
			"Forwarded", "for="+trustedPeer.String(), "X-Real-IP", trustedPeer.String())), http.StatusUnauthorized, "",
			"untrusted with forwarded headers naming the trusted peer")

		// Through a remote repository, with the administrator's token: the
		// upstream request carries none of the spellings.
		got := w.send(w.untrusted, http.MethodGet, "/artifactory/sso-remote/file.txt",
			with(headers("REMOTE_USER", "mallory", "Remote-User", "mallory", "remote_user", "mallory"), w.adminToken), "")
		if got.status != http.StatusOK || got.body != "from upstream" {
			t.Fatalf("remote download: %d %s", got.status, got.body)
		}
		reqs := w.upstream.Requests()
		if len(reqs) == 0 {
			t.Fatal("the upstream was never asked")
		}
		for _, r := range reqs {
			noRemoteUser(t, r.Header, "the upstream")
		}

		// HTTP SSO off: the trusted peer's header is stripped as well.
		w.putSSO(`{"http_sso_proxied":false}`, http.StatusOK)
		mustBe(t, w.whoami(w.trusted, remoteUser("mallory")), http.StatusUnauthorized, "", "trusted with HTTP SSO off")
		if strings.Contains(w.log.String(), "mallory") {
			t.Fatalf("the access log names the asserted user:\n%s", w.log)
		}
		if _, found := w.user("mallory"); found {
			t.Fatal("a spoofed header stored a user")
		}

		// No trusted proxy, with a document stored enabled before the list
		// was emptied (no API enables it without one): nobody is trusted.
		empty := newProxyWorld(t, backend, nil, nil)
		if err := empty.rt.Store.Configs().Put(t.Context(), configdoc.ConfigDocument{
			Kind: configdoc.ConfigHTTPSSO, Key: "default", Enabled: true, Updated: time.Now(),
			Document: []byte(`{"http_sso_proxied":true,"auto_create_user":true,` +
				`"remote_user_request_variable":"REMOTE_USER","revision":"stored-before"}`),
		}); err != nil {
			t.Fatal(err)
		}
		empty.rt.HTTPSSO.Invalidate()
		mustBe(t, empty.whoami(empty.trusted, remoteUser("mallory")), http.StatusUnauthorized, "", "no trusted proxy")
		if strings.Contains(empty.log.String(), "mallory") {
			t.Fatal("the access log names the asserted user")
		}
	})
}

// TestAccHTTPSSOLoginAdminNameRefused: the header never signs in the
// internal administrator (decision 11), and the refusal counts no failure,
// so the administrator's password and token keep working.
func TestAccHTTPSSOLoginAdminNameRefused(t *testing.T) {
	forBackends(t, func(t *testing.T, backend string) {
		w := newProxyWorld(t, backend, trustedProxies, nil)
		// Written on first, so enabling keeps the administrator's password.
		w.call(http.MethodPut, internalSwitch, "application/json", `{"enabled":true}`, http.StatusOK)
		w.putSSO(`{"http_sso_proxied":true}`, http.StatusOK)
		failures := func() int {
			u, err := w.rt.Store.Users().Get(t.Context(), "admin")
			if err != nil {
				t.Fatal(err)
			}
			return u.FailedLogins
		}
		before := failures()
		for _, name := range []string{"admin", "ADMIN", "Admin"} {
			mustBe(t, w.whoami(w.trusted, remoteUser(name)), http.StatusUnauthorized, "", "proxied "+name)
		}
		if after := failures(); after != before {
			t.Fatalf("the refusals counted %d failures", after-before)
		}
		mustBe(t, w.whoami(w.trusted, with(http.Header{}, basic("admin", "pw"))), http.StatusOK, "admin",
			"the administrator's password")
		mustBe(t, w.whoami(w.trusted, with(http.Header{}, w.adminToken)), http.StatusOK, "admin",
			"the administrator's token")
	})
}

// TestAccHTTPSSOLoginCredentialsWin: explicit credentials beside the header
// are what authenticate, and a failed credential is refused without the
// header being consulted.
func TestAccHTTPSSOLoginCredentialsWin(t *testing.T) {
	forBackends(t, func(t *testing.T, backend string) {
		w := newProxyWorld(t, backend, trustedProxies, nil)
		w.putSSO(`{"http_sso_proxied":true}`, http.StatusOK)
		got := w.send(w.trusted, http.MethodGet, httpSSOPath, with(remoteUser("alice"), w.adminToken), "")
		mustBe(t, got, http.StatusOK, "admin", "a token beside the header")
		mustBe(t, w.whoami(w.trusted, with(remoteUser("alice"), basic("nobody", "wrong"))), http.StatusUnauthorized, "",
			"a wrong password beside the header")
		if _, found := w.user("alice"); found {
			t.Fatal("the header was consulted beside credentials")
		}
	})
}

// TestAccHTTPSSOLoginInvalidValues: from a trusted peer, every refused value
// answers 401 and signs nobody in.
func TestAccHTTPSSOLoginInvalidValues(t *testing.T) {
	forBackends(t, func(t *testing.T, backend string) {
		w := newProxyWorld(t, backend, trustedProxies, nil)
		w.putSSO(`{"http_sso_proxied":true}`, http.StatusOK)
		for name, h := range map[string]http.Header{
			"two values":     headers("REMOTE_USER", "alice", "REMOTE_USER", "mallory"),
			"two spellings":  headers("REMOTE_USER", "alice", "Remote-User", "mallory"),
			"empty":          headers("REMOTE_USER", ""),
			"blank":          headers("REMOTE_USER", "   "),
			"tab":            headers("REMOTE_USER", "al\tice"),
			"over-long":      headers("REMOTE_USER", strings.Repeat("a", 257)),
			"invalid name":   headers("REMOTE_USER", "a/b"),
			"backslash name": headers("REMOTE_USER", `a\b`),
		} {
			mustBe(t, w.whoami(w.trusted, h), http.StatusUnauthorized, "", name)
		}
		// A control byte other than tab never reaches the middleware: the
		// server refuses the request line first. Sent raw, since a Go client
		// refuses to send it.
		for _, b := range []byte{0x00, 0x01, 0x1f, 0x7f} {
			status := w.raw(fmt.Sprintf("GET /artifactory/api/repositories HTTP/1.1\r\nHost: x\r\nREMOTE_USER: al%cice\r\n"+
				"Connection: close\r\n\r\n", b))
			if status != http.StatusBadRequest && status != http.StatusUnauthorized {
				t.Fatalf("a control byte %#x: %d", b, status)
			}
		}
		if strings.Contains(w.log.String(), "user=alice") || strings.Contains(w.log.String(), "user=mallory") {
			t.Fatal("a refused value signed someone in")
		}
	})
}

// raw writes request as the trusted peer and returns the status line's code.
func (w *proxyWorld) raw(request string) int {
	w.t.Helper()
	c, err := w.trusted.Transport.(*http.Transport).DialContext(w.t.Context(), "tcp", strings.TrimPrefix(w.url, "http://")) //nolint:forcetypeassert // Client's own
	if err != nil {
		w.t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(c, request); err != nil {
		w.t.Fatal(err)
	}
	var proto string
	var status int
	if _, err := fmt.Fscan(c, &proto, &status); err != nil {
		w.t.Fatal(err)
	}
	return status
}

// TestAccHTTPSSOLoginLDAPGroups: with sync_ldap_groups on, the proxied
// user's LDAP groups become memberships of the local ldap-realm groups that
// grant access; a group the directory drops is left at the next
// publication (decision 19); a directory that cannot be reached changes
// none.
func TestAccHTTPSSOLoginLDAPGroups(t *testing.T) {
	ep := containertest.OpenLDAP(t)
	accesstest.SeedDirectory(t, ep)
	accesstest.SeedDirectoryGroups(t, ep)
	forBackends(t, func(t *testing.T, backend string) {
		defer accesstest.SetGroupMembers(t, ep, accesstest.Developers, accesstest.Developers.Members...)
		w := newProxyWorld(t, backend, trustedProxies, ep.CA)
		ctx := t.Context()
		w.call(http.MethodPut, internalSwitch, "application/json", `{"enabled":true}`, http.StatusOK)
		w.call(http.MethodPost, "/access/api/v1/ldap/settings", "application/json",
			ldapBody(ep, "corp", ep.TLSURL(ep.BaseDN), nil), http.StatusCreated)
		w.call(http.MethodPost, ldapGroups, "application/json", staticGroups, http.StatusCreated)
		if err := w.rt.Store.Groups().Create(ctx, accesstest.Group{Name: "developers", Realm: realmLDAP}); err != nil {
			t.Fatal(err)
		}
		if err := w.rt.Store.Permissions().Delete(ctx, "Anything"); err != nil {
			t.Fatal(err)
		}
		if err := w.rt.Store.Repos().Create(ctx, *repo.Defaults(&repo.Config{Key: "libs-local", Class: repo.Local})); err != nil {
			t.Fatal(err)
		}
		if err := w.rt.Store.Permissions().Create(ctx, accesstest.Permission{
			Name: "developers-libs",
			Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
				Actions: accesstest.Grants{Groups: map[string]api.Actions{"developers": api.ActionRead}},
				Targets: map[string]accesstest.Target{"libs-local": {Include: []string{"**"}}},
			}},
		}); err != nil {
			t.Fatal(err)
		}
		w.call(http.MethodPut, "/artifactory/libs-local/team.txt", "text/plain", "team only", http.StatusCreated)
		const sso = `{"http_sso_proxied":true,"sync_ldap_groups":true}`
		w.putSSO(sso, http.StatusOK)
		read := func(want int, what string) {
			t.Helper()
			got := w.send(w.trusted, http.MethodGet, "/artifactory/libs-local/team.txt", remoteUser("alice"), "")
			mustBe(t, got, want, "alice", what)
		}
		read(http.StatusOK, "alice in Developers")
		if u, _ := w.user("alice"); !slices.Contains(u.Groups, "developers") || u.Realm != realmHTTPSSO {
			t.Fatalf("after the first publication: %+v", u)
		}

		// The directory drops Alice; the next publication (a settings write
		// ends the remembered one) leaves the group.
		accesstest.SetGroupMembers(t, ep, accesstest.Developers, accesstest.Bob)
		w.putSSO(sso, http.StatusOK)
		read(http.StatusForbidden, "alice out of Developers")
		if u, _ := w.user("alice"); slices.Contains(u.Groups, "developers") {
			t.Fatalf("a dropped group stayed: %+v", u)
		}

		// Back in the group, then the directory is unreachable: the
		// publication reads no groups, and the membership stays.
		accesstest.SetGroupMembers(t, ep, accesstest.Developers, accesstest.Alice, accesstest.Bob)
		w.putSSO(sso, http.StatusOK)
		read(http.StatusOK, "alice back in Developers")
		w.call(http.MethodPut, "/access/api/v1/ldap/settings", "application/json",
			ldapBody(ep, "corp", "ldaps://127.0.0.1:1/"+ep.BaseDN, nil), http.StatusOK)
		w.putSSO(sso, http.StatusOK)
		read(http.StatusOK, "the directory unreachable")
		if u, _ := w.user("alice"); !slices.Contains(u.Groups, "developers") {
			t.Fatalf("an unreachable directory changed the memberships: %+v", u)
		}
	})
}

// TestAccHTTPSSOLoginRequiresTrustedProxies: enabling HTTP SSO, over REST or
// a descriptor PATCH, answers 400 while http_sso.trusted_proxies is empty
// and 200 with one.
func TestAccHTTPSSOLoginRequiresTrustedProxies(t *testing.T) {
	forBackends(t, func(t *testing.T, backend string) {
		none := newProxyWorld(t, backend, nil, nil)
		if body := none.putSSO(`{"http_sso_proxied":true}`, http.StatusBadRequest); !strings.Contains(body,
			"http_sso_proxied: HTTP SSO needs http_sso.trusted_proxies") {
			t.Fatalf("REST: %s", body)
		}
		if body := none.patchSSO("    httpSsoProxied: true\n", http.StatusBadRequest); !strings.Contains(body,
			"httpSsoProxied: HTTP SSO needs http_sso.trusted_proxies") {
			t.Fatalf("descriptor: %s", body)
		}
		if all, err := none.rt.Store.Configs().List(t.Context(), "http_sso"); err != nil || len(all) != 0 {
			t.Fatalf("a refused enable was stored: %d %v", len(all), err)
		}
		some := newProxyWorld(t, backend, trustedProxies, nil)
		some.putSSO(`{"http_sso_proxied":true}`, http.StatusOK)
		some.patchSSO("    httpSsoProxied: true\n    syncLdapGroups: true\n", http.StatusOK)
	})
}

// TestAccHTTPSSOLoginInternalPasswordDefault: enabling HTTP SSO with the
// internal password switch never written turns it off, over REST and the
// descriptor, and the next internal password login is refused without a
// restart (ruling R16); disabling with nothing else enabled lets the next
// internal login turn it back on. A switch written beforehand is kept.
func TestAccHTTPSSOLoginInternalPasswordDefault(t *testing.T) {
	adminBasic := with(http.Header{}, basic("admin", "pw"))
	for name, enable := range map[string]func(*proxyWorld){
		"rest":       func(w *proxyWorld) { w.putSSO(`{"http_sso_proxied":true}`, http.StatusOK) },
		"descriptor": func(w *proxyWorld) { w.patchSSO("    httpSsoProxied: true\n", http.StatusOK) },
	} {
		t.Run(name, func(t *testing.T) {
			forBackends(t, func(t *testing.T, backend string) {
				w := newProxyWorld(t, backend, trustedProxies, nil)
				if !w.internalSwitchOn() {
					t.Fatal("the switch reads off before anything")
				}
				enable(w)
				if w.internalSwitchOn() {
					t.Fatal("enabling left the switch on")
				}
				mustBe(t, w.whoami(w.untrusted, adminBasic), http.StatusUnauthorized, "", "an internal password while off")
				w.putSSO(`{"http_sso_proxied":false}`, http.StatusOK)
				mustBe(t, w.whoami(w.untrusted, adminBasic), http.StatusOK, "admin", "the first internal login after disabling")
				if !w.internalSwitchOn() {
					t.Fatal("the internal login did not turn the switch back on")
				}
			})
		})
	}
	t.Run("written_before", func(t *testing.T) {
		forBackends(t, func(t *testing.T, backend string) {
			w := newProxyWorld(t, backend, trustedProxies, nil)
			w.call(http.MethodPut, internalSwitch, "application/json", `{"enabled":true}`, http.StatusOK)
			w.putSSO(`{"http_sso_proxied":true}`, http.StatusOK)
			w.patchSSO("    syncLdapGroups: true\n", http.StatusOK)
			if !w.internalSwitchOn() {
				t.Fatal("an administrator's switch was overwritten")
			}
			mustBe(t, w.whoami(w.untrusted, adminBasic), http.StatusOK, "admin", "the kept internal password")
		})
	})
}

// TestAccHTTPSSOAdministratorBasicSuspension pins how an administrator's Basic
// GET of /access/api/v2/users/... comes to answer 403 after HTTP SSO is
// enabled, the likely cause of issue 2745's one sighting, whose answer was not
// recorded. It is not the switch's answer: with the switch off an
// internal password is refused 401, like any wrong password, and that
// refusal counts toward the name's temporary login suspension (decision
// 0005, "The temporary login suspension"). From the second refusal in a row
// every Basic request with that name answers 403, the right password
// included, whatever the switch says by then, and a token still gets in. The
// state is per node, so a second member of a cluster answers 401 or 403
// from its own count. The lock policy's long delay keeps the test off the
// clock: no request waits for a suspension to end.
func TestAccHTTPSSOAdministratorBasicSuspension(t *testing.T) {
	const (
		route   = "/access/api/v2/users/admin"
		blocked = "This request is blocked due to recurrent login failures"
	)
	adminBasic := with(http.Header{}, basic("admin", "pw"))
	forBackends(t, func(t *testing.T, backend string) {
		w := newProxyWorld(t, backend, trustedProxies, nil)
		w.call(http.MethodPut, "/access/api/v1/config/security/user_lock_policy", "application/json",
			`{"clientLoginSuspensionEnabled":true,"maxLoginDelayIncorrectAttempts":2,`+
				`"baseLoginDelayMillis":600000,"maxLoginDelayMillis":600000}`, http.StatusOK)
		w.putSSO(`{"http_sso_proxied":true}`, http.StatusOK)
		if w.internalSwitchOn() {
			t.Fatal("enabling left the switch on")
		}
		read := func(what string, h http.Header, want int) answer {
			t.Helper()
			a := w.send(w.untrusted, http.MethodGet, route, h, "")
			if a.status != want {
				t.Fatalf("%s: %d, want %d: %s", what, a.status, want, a.body)
			}
			return a
		}
		// The switch's own refusal is a 401, twice, and each counts.
		for i := range 2 {
			if a := read(fmt.Sprintf("internal password %d with the switch off", i+1), adminBasic, http.StatusUnauthorized); strings.Contains(a.body, blocked) {
				t.Fatalf("refusal %d is already the suspension: %s", i+1, a.body)
			}
		}
		if a := read("the third", adminBasic, http.StatusForbidden); !strings.Contains(a.body, blocked) {
			t.Fatalf("the 403 is not the suspension's: %s", a.body)
		}
		// A name that never failed is refused 401: the 403 is the name's.
		read("another name", with(http.Header{}, basic("someone", "pw")), http.StatusUnauthorized)
		// The administrator's token is the documented way in and is never
		// suspended; with the switch written on, the suspension still holds.
		read("the administrator's token", with(http.Header{}, w.adminToken), http.StatusOK)
		w.call(http.MethodPut, internalSwitch, "application/json", `{"enabled":true}`, http.StatusOK)
		if a := read("the right password after the switch is on", adminBasic, http.StatusForbidden); !strings.Contains(a.body, blocked) {
			t.Fatalf("the 403 is not the suspension's: %s", a.body)
		}
	})
}

// TestAccHTTPSSOLoginRepublishesOnSettingsChange: a sign-in is remembered
// under the settings revision, so the next request with unchanged settings
// publishes nothing (a user deleted meanwhile is refused), and a settings
// change makes it publish again (the user is created again). A user
// disabled after a remembered sign-in is refused. Disabling HTTP SSO, over
// REST or the descriptor, applies on the very next request.
func TestAccHTTPSSOLoginRepublishesOnSettingsChange(t *testing.T) {
	forBackends(t, func(t *testing.T, backend string) {
		w := newProxyWorld(t, backend, trustedProxies, nil)
		ctx := t.Context()
		w.putSSO(`{"http_sso_proxied":true}`, http.StatusOK)
		mustBe(t, w.whoami(w.trusted, remoteUser("alice")), http.StatusOK, "alice", "the first sign-in")
		if err := w.rt.Store.Users().Delete(ctx, "alice"); err != nil {
			t.Fatal(err)
		}
		mustBe(t, w.whoami(w.trusted, remoteUser("alice")), http.StatusUnauthorized, "",
			"a remembered sign-in of a deleted user")
		w.putSSO(`{"http_sso_proxied":true,"sync_ldap_groups":true}`, http.StatusOK)
		mustBe(t, w.whoami(w.trusted, remoteUser("alice")), http.StatusOK, "alice", "the sign-in after a settings change")
		if _, found := w.user("alice"); !found {
			t.Fatal("the settings change did not publish again")
		}
		u, err := w.rt.Store.Users().Get(ctx, "alice")
		if err != nil {
			t.Fatal(err)
		}
		u.Status = accesstest.UserDisabled
		if err := w.rt.Store.Users().Update(ctx, u); err != nil {
			t.Fatal(err)
		}
		mustBe(t, w.whoami(w.trusted, remoteUser("alice")), http.StatusUnauthorized, "",
			"a remembered sign-in of a disabled user")
	})
	for name, disable := range map[string]func(*proxyWorld){
		"disable":            func(w *proxyWorld) { w.putSSO(`{"http_sso_proxied":false}`, http.StatusOK) },
		"descriptor_disable": func(w *proxyWorld) { w.patchSSO("    httpSsoProxied: false\n", http.StatusOK) },
	} {
		t.Run(name, func(t *testing.T) {
			forBackends(t, func(t *testing.T, backend string) {
				w := newProxyWorld(t, backend, trustedProxies, nil)
				w.putSSO(`{"http_sso_proxied":true}`, http.StatusOK)
				mustBe(t, w.whoami(w.trusted, remoteUser("alice")), http.StatusOK, "alice", "before disabling")
				disable(w)
				// The very next request: no wait, no clock change.
				mustBe(t, w.whoami(w.trusted, remoteUser("alice")), http.StatusUnauthorized, "", "after disabling")
			})
		})
	}
}
