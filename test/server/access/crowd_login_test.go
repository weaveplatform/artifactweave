package access_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/token"
	"github.com/weaveplatform/artifactweave/internal/app"
	"github.com/weaveplatform/artifactweave/internal/app/config"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/pkg/containertest"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

const (
	crowdAppName = "artifactweave"
	crowdFile    = "/artifactory/crowd-libs/hello.txt"
	// crowdTimeout is RuntimeOptions.CrowdTimeout here: the slow model is
	// given up on in this time rather than the client's 10 s.
	crowdTimeout = 200 * time.Millisecond
)

// crowdPasswords are the model's users' passwords, which no log line or
// response body may hold.
var crowdPasswords = map[string]string{
	"alice": "alice-crowd-password", "bob": "bob-crowd-password", "carol": "carol-crowd-password",
	"dave": "dave-crowd-password", "erin": "erin-crowd-password", "frank": "frank-crowd-password",
	"admin": "admin-crowd-password",
}

// crowdLogin is one backend's runtime, opened as serve opens it, with the
// Crowd model it trusts, the router over it, and a capturing log.
type crowdLogin struct {
	t       *testing.T
	backend string
	rt      *app.Runtime
	h       http.Handler
	model   *accesstest.Crowd
	logs    *syncBuffer
	token   map[string]string
	bodies  []string
}

// openCrowdLogin starts the Crowd model, the runtime trusting its CA (unless
// untrusted) with CrowdTimeout set, a local repository readable by the
// developers group and by the auto-join group crowd-users, and the lock
// policy on.
func openCrowdLogin(t *testing.T, backend string, untrusted bool, tune ...func(*app.RuntimeOptions)) *crowdLogin {
	t.Helper()
	return openCrowdLoginConfig(t, ldapWorldConfig(t, backend), backend, untrusted, tune...)
}

// openCrowdLoginConfig is openCrowdLogin over cfg, for a test that needs a
// configuration key of its own (mfa.enabled in mfa_test.go).
func openCrowdLoginConfig(t *testing.T, cfg config.Config, backend string, untrusted bool, tune ...func(*app.RuntimeOptions)) *crowdLogin {
	t.Helper()
	m := accesstest.StartCrowd(t, accesstest.CrowdOptions{AppName: crowdAppName, AppPassword: crowdSecret})
	for _, name := range []string{"alice", "bob", "carol", "dave", "frank"} {
		m.AddUser(name, crowdPasswords[name], name+"@crowd.example.test", true, "developers", "Ops")
	}
	m.AddUser("admin", crowdPasswords["admin"], "admin@crowd.example.test", true, "developers")
	opts := harness.AppOptions()
	if !untrusted {
		opts.CrowdRootCAs = m.CertPool()
	}
	opts.CrowdTimeout = crowdTimeout
	for _, f := range tune {
		f(&opts)
	}
	logs := &syncBuffer{}
	logger := slog.New(slog.NewJSONHandler(logs, nil))
	rt, err := app.OpenRuntime(t.Context(), cfg, logger, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := rt.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	w := &crowdLogin{
		t: t, backend: backend, rt: rt, model: m, logs: logs,
		h: harness.Router(harness.Config{
			Store: rt.Store, Auth: rt.Auth, Tokens: rt.Tokens, Blobs: rt.Blobs, Keys: rt.Keys, LDAP: rt.LDAP,
			External: rt.External, AllowBasicAuthTokens: true, Logger: logger,
		}),
	}
	issued, err := rt.Tokens.Issue(t.Context(), token.Request{Username: "admin", ByAdmin: true})
	if err != nil {
		t.Fatal(err)
	}
	w.token = bearerAuth(issued.AccessToken)
	ctx := t.Context()
	for _, g := range []accesstest.Group{{Name: "developers"}, {Name: "ops"}, {Name: "crowd-users", AutoJoin: true}} {
		if err := rt.Store.Groups().Create(ctx, g); err != nil {
			t.Fatal(err)
		}
	}
	if err := rt.Store.Repos().Create(ctx, *repo.Defaults(&repo.Config{Key: "crowd-libs", Class: repo.Local})); err != nil {
		t.Fatal(err)
	}
	for name, group := range map[string]string{"developers-read": "developers", "crowd-users-read": "crowd-users"} {
		if err := rt.Store.Permissions().Create(ctx, accesstest.Permission{
			Name: name,
			Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
				Actions: accesstest.Grants{Groups: map[string]api.Actions{group: api.ActionRead}},
				Targets: map[string]accesstest.Target{"crowd-libs": {Include: []string{"**"}}},
			}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	w.call(http.MethodPut, crowdFile, w.token, "hello", http.StatusCreated)
	w.call(http.MethodPut, secLockPol, w.token, `{"enabled":true,"loginAttempts":5}`, http.StatusOK)
	return w
}

// call sends a request and keeps the answer's body for the secret scan.
func (w *crowdLogin) call(method, path string, creds map[string]string, body string, want int) string {
	w.t.Helper()
	headers := map[string]string{}
	for k, v := range creds {
		headers[k] = v
	}
	if body != "" && headers["Content-Type"] == "" {
		headers["Content-Type"] = "application/json"
	}
	rec := do(w.t, w.h, method, path, headers, body)
	w.bodies = append(w.bodies, rec.Body.String())
	if rec.Code != want {
		w.t.Fatalf("%s %s: %d, want %d: %s", method, path, rec.Code, want, rec.Body)
	}
	return rec.Body.String()
}

// crowdSettings writes the Crowd settings through the Access API, as an
// administrator token: enabled, at the model, with extra on top.
func (w *crowdLogin) crowdSettings(extra map[string]any) {
	w.t.Helper()
	b := map[string]any{
		"enable_integration": true, "server_url": w.model.URL(), "application_name": crowdAppName,
		"password": crowdSecret, "auto_user_creation": true, "allow_user_to_access_profile": true,
	}
	for k, v := range extra {
		b[k] = v
	}
	body, _ := json.Marshal(b)
	w.call(http.MethodPut, crowdPath, w.token, string(body), http.StatusOK)
}

// internalPasswords reads the internal password switch with the token,
// never Basic: an internal Basic login may write it back on.
func (w *crowdLogin) internalPasswords() bool {
	w.t.Helper()
	var st struct{ Enabled *bool }
	if err := json.Unmarshal([]byte(w.call(http.MethodGet, internalSwitch, w.token, "", http.StatusOK)), &st); err != nil {
		w.t.Fatal(err)
	}
	return st.Enabled != nil && *st.Enabled
}

func (w *crowdLogin) setInternalPasswords(on bool) {
	w.t.Helper()
	body := `{"enabled":false}`
	if on {
		body = `{"enabled":true}`
	}
	w.call(http.MethodPut, internalSwitch, w.token, body, http.StatusOK)
}

func (w *crowdLogin) user(name string) accesstest.User {
	w.t.Helper()
	u, err := w.rt.Store.Users().Get(w.t.Context(), name)
	if err != nil {
		w.t.Fatalf("user %s: %v", name, err)
	}
	return u
}

func (w *crowdLogin) crowdUser(name string) map[string]string {
	return basic(name, crowdPasswords[name])
}

// noSecrets fails if a log line or a response body holds a Crowd password,
// the application password or one of tokens.
func (w *crowdLogin) noSecrets(tokens ...string) {
	w.t.Helper()
	secrets := append(slices.Collect(func(yield func(string) bool) {
		for _, v := range crowdPasswords {
			if !yield(v) {
				return
			}
		}
	}), crowdSecret)
	secrets = append(secrets, tokens...)
	for _, s := range secrets {
		if strings.Contains(w.logs.String(), s) {
			w.t.Fatalf("the log holds a secret: %s", w.logs.String())
		}
		for _, b := range w.bodies {
			if strings.Contains(b, s) {
				w.t.Fatalf("a response holds a secret: %s", b)
			}
		}
	}
}

// TestAccCrowdLogin runs against the Crowd model, on SQLite and PostgreSQL,
// through the runtime as serve opens it: a correct Crowd password over Basic
// authenticates and the request acts through the provider-owned membership
// the login published; a wrong one answers 401 and counts toward the lock
// policy; ALICE is checked as alice; and no log line or response body holds
// a password, the application password or a model token.
func TestAccCrowdLogin(t *testing.T) {
	forBackends(t, func(t *testing.T, backend string) {
		w := openCrowdLogin(t, backend, false)
		tok := w.model.IssueToken("alice")
		// Before Crowd is enabled, a Crowd password is refused and Crowd is
		// never asked.
		w.call(http.MethodGet, crowdFile, w.crowdUser("alice"), "", http.StatusUnauthorized)
		if w.model.Calls("authentication") != 0 {
			t.Fatal("a disabled Crowd was asked")
		}
		w.crowdSettings(nil)
		w.call(http.MethodGet, crowdFile, w.crowdUser("alice"), "", http.StatusOK)
		alice := w.user("alice")
		if alice.Realm != "crowd" || !slices.Contains(alice.Groups, "developers") || slices.Contains(alice.Groups, "ops") {
			t.Fatalf("alice: %+v", alice)
		}
		w.call(http.MethodGet, crowdFile, basic("ALICE", crowdPasswords["alice"]), "", http.StatusOK)
		if _, err := w.rt.Store.Users().Get(t.Context(), "ALICE"); err == nil {
			t.Fatal("ALICE was stored apart from alice")
		}

		w.call(http.MethodGet, crowdFile, w.crowdUser("bob"), "", http.StatusOK)
		w.call(http.MethodGet, crowdFile, basic("bob", "wrong"), "", http.StatusUnauthorized)
		if n := w.user("bob").FailedLogins; n != 1 {
			t.Fatalf("a refused Crowd password counted %d failures, want 1", n)
		}
		w.noSecrets(tok)
	})
}

// TestAccCrowdLoginAutoCreateAndTransient runs against the Crowd model: with
// auto_user_creation on, the first sign-in stores a crowd-realm user with
// Crowd's email and the profile flag; with it off, nothing is stored and
// the user acts transient, in the auto-join groups only.
func TestAccCrowdLoginAutoCreateAndTransient(t *testing.T) {
	forBackends(t, func(t *testing.T, backend string) {
		w := openCrowdLogin(t, backend, false)
		w.crowdSettings(nil)
		w.call(http.MethodGet, crowdFile, w.crowdUser("carol"), "", http.StatusOK)
		var carol struct {
			Realm            string `json:"realm"`
			Email            string `json:"email"`
			ProfileUpdatable bool   `json:"profile_updatable"`
		}
		if err := json.Unmarshal([]byte(w.call(http.MethodGet, "/access/api/v2/users/carol", w.token, "",
			http.StatusOK)), &carol); err != nil {
			t.Fatal(err)
		}
		if carol.Realm != "crowd" || carol.Email != "carol@crowd.example.test" || !carol.ProfileUpdatable {
			t.Fatalf("carol: %+v", carol)
		}

		w.crowdSettings(map[string]any{"auto_user_creation": false})
		// Dave is not stored: he acts in the auto-join groups, and Crowd's
		// groups are not published for him (XR-02).
		w.call(http.MethodGet, crowdFile, w.crowdUser("dave"), "", http.StatusOK)
		w.call(http.MethodGet, "/access/api/v2/users/dave", w.token, "", http.StatusNotFound)
		if owned, err := w.rt.Store.ExternalMemberships().Owned(t.Context(), "crowd:default", "dave"); err != nil || len(owned) != 0 {
			t.Fatalf("a transient user's groups were published: %v %v", owned, err)
		}
	})
}

// TestAccCrowdLoginAdminNameRefused runs against the Crowd model, which has
// a user named admin: the Crowd password for the name of the internal
// administrator answers 401, publishes nothing and counts no failure
// against the administrator, whose internal password and token keep
// working (owner decision 11).
func TestAccCrowdLoginAdminNameRefused(t *testing.T) {
	forBackends(t, func(t *testing.T, backend string) {
		w := openCrowdLogin(t, backend, false)
		w.setInternalPasswords(true)
		w.crowdSettings(nil)
		before := w.user("admin")
		w.call(http.MethodGet, crowdFile, w.crowdUser("admin"), "", http.StatusUnauthorized)
		if w.model.Calls("authentication") != 1 {
			t.Fatal("Crowd was not asked about admin")
		}
		after := w.user("admin")
		if after.FailedLogins != before.FailedLogins || after.Realm != before.Realm ||
			!slices.Equal(after.Groups, before.Groups) {
			t.Fatalf("the refused sign-in changed admin: %+v, was %+v", after, before)
		}
		w.call(http.MethodGet, crowdFile, admin, "", http.StatusOK)
		w.call(http.MethodGet, crowdFile, w.token, "", http.StatusOK)
	})
}

// TestAccCrowdLoginGroupsPublished runs against the Crowd model, which
// names developers and Ops: only the exact local name joins, as a
// Crowd-owned membership, and the administrator's ops membership is never
// touched. Off, a later sign-in without developers keeps it; on, it leaves
// it; a failed group read changes nothing in either mode.
func TestAccCrowdLoginGroupsPublished(t *testing.T) {
	type world struct {
		*crowdLogin
		erin func()
	}
	open := func(t *testing.T, backend string) world {
		t.Helper()
		w := openCrowdLogin(t, backend, false)
		ctx := t.Context()
		if err := w.rt.Store.Users().Create(ctx, accesstest.User{Name: "erin", Realm: "crowd", Groups: []string{"crowd-users", "ops"}}); err != nil {
			t.Fatal(err)
		}
		w.model.AddUser("erin", crowdPasswords["erin"], "erin@crowd.example.test", true, "developers", "Ops")
		w.crowdSettings(nil)
		login := func() {
			t.Helper()
			w.call(http.MethodGet, crowdFile, w.crowdUser("erin"), "", http.StatusOK)
		}
		login()
		groups := w.user("erin").Groups
		if !slices.Equal(groups, []string{"crowd-users", "developers", "ops"}) {
			t.Fatalf("erin after the first sign-in: %v", groups)
		}
		owned, err := w.rt.Store.ExternalMemberships().Owned(ctx, "crowd:default", "erin")
		if err != nil || !slices.Equal(owned, []string{"developers"}) {
			t.Fatalf("Crowd owns %v, %v", owned, err)
		}
		return world{crowdLogin: w, erin: login}
	}
	// second signs erin in again, fresh: a settings write ends the
	// remembered login, so Crowd's current groups are read.
	second := func(w world, override bool) []string {
		w.t.Helper()
		w.crowdSettings(map[string]any{"override_all_groups_upon_login": override})
		w.erin()
		return w.user("erin").Groups
	}
	t.Run("override_off", func(t *testing.T) {
		forBackends(t, func(t *testing.T, backend string) {
			w := open(t, backend)
			w.model.AddUser("erin", crowdPasswords["erin"], "erin@crowd.example.test", true, "Ops")
			if got := second(w, false); !slices.Equal(got, []string{"crowd-users", "developers", "ops"}) {
				t.Fatalf("off: %v", got)
			}
		})
	})
	t.Run("override_on", func(t *testing.T) {
		forBackends(t, func(t *testing.T, backend string) {
			w := open(t, backend)
			w.model.AddUser("erin", crowdPasswords["erin"], "erin@crowd.example.test", true, "Ops")
			if got := second(w, true); !slices.Equal(got, []string{"crowd-users", "ops"}) {
				t.Fatalf("on: %v", got)
			}
		})
	})
	t.Run("groups_fail", func(t *testing.T) {
		forBackends(t, func(t *testing.T, backend string) {
			w := open(t, backend)
			w.model.AddUser("erin", crowdPasswords["erin"], "erin@crowd.example.test", true)
			w.model.Fault(accesstest.CrowdGroupsError)
			for _, override := range []bool{false, true} {
				if got := second(w, override); !slices.Equal(got, []string{"crowd-users", "developers", "ops"}) {
					t.Fatalf("override %t with the groups unreadable: %v", override, got)
				}
			}
		})
	})
}

// TestAccCrowdLoginSettingsChangeEndsRemembered runs
// against the Crowd model: a remembered password is answered without Crowd
// until a settings write, after which the next request asks Crowd again.
func TestAccCrowdLoginSettingsChangeEndsRemembered(t *testing.T) {
	forBackends(t, func(t *testing.T, backend string) {
		w := openCrowdLogin(t, backend, false)
		w.crowdSettings(nil)
		for range 3 {
			w.call(http.MethodGet, crowdFile, w.crowdUser("alice"), "", http.StatusOK)
		}
		if n := w.model.Calls("authentication"); n != 1 {
			t.Fatalf("%d Crowd calls for one remembered password", n)
		}
		w.crowdSettings(map[string]any{"session_validation_interval": 10})
		w.call(http.MethodGet, crowdFile, w.crowdUser("alice"), "", http.StatusOK)
		if n := w.model.Calls("authentication"); n != 2 {
			t.Fatalf("after a settings change: %d Crowd calls, want 2", n)
		}
	})
}

// TestAccCrowdLoginUnavailable runs against the Crowd model while it is
// down, slow past CrowdTimeout, answering 5xx, or refusing the
// application password: a Crowd user is refused with no failure counted,
// the administrator's token works, and, with the switch on, so does the
// administrator's internal password, with no Crowd call.
func TestAccCrowdLoginUnavailable(t *testing.T) {
	forBackends(t, func(t *testing.T, backend string) {
		w := openCrowdLogin(t, backend, false)
		if err := w.rt.Store.Users().Create(t.Context(), accesstest.User{Name: "frank", Realm: "crowd"}); err != nil {
			t.Fatal(err)
		}
		w.setInternalPasswords(true)
		for _, tc := range []struct {
			name  string
			fault accesstest.CrowdFault
		}{
			{"down", accesstest.CrowdDown},
			{"5xx", accesstest.CrowdServerError},
			{"slow", accesstest.CrowdSlow},
			{"wrong_application_password", accesstest.CrowdHealthy},
		} {
			t.Run(tc.name, func(t *testing.T) {
				extra := map[string]any{}
				if tc.fault == accesstest.CrowdHealthy {
					extra["password"] = "not-the-application-password"
				}
				w.model.Fault(accesstest.CrowdHealthy)
				w.crowdSettings(extra)
				w.model.Fault(tc.fault)
				w.call(http.MethodGet, crowdFile, w.crowdUser("frank"), "", http.StatusUnauthorized)
				if n := w.user("frank").FailedLogins; n != 0 {
					t.Fatalf("an unavailable Crowd counted %d failures", n)
				}
				w.call(http.MethodGet, crowdFile, w.token, "", http.StatusOK)
				calls := w.model.Calls("authentication")
				w.call(http.MethodGet, crowdFile, admin, "", http.StatusOK)
				if w.model.Calls("authentication") != calls {
					t.Fatal("the administrator's internal password asked Crowd")
				}
			})
		}
		w.model.Fault(accesstest.CrowdHealthy)
		if !strings.Contains(w.logs.String(), "Crowd refused the application name or password") ||
			!strings.Contains(w.logs.String(), `"host":"127.0.0.1"`) {
			t.Fatalf("no warning named the host: %s", w.logs.String())
		}
		w.noSecrets()
	})
}

// TestAccCrowdLoginAfterLDAPRefusal runs an OpenLDAP directory and then
// against the Crowd model, which is down: the directory refuses the
// password and Crowd cannot answer, so the login answers 401. The merged
// ID-02 outcome rule (authn.viaExternalPasswords) keeps the directory's
// refusal when a later provider cannot answer, so the stored LDAP user's
// failure count goes up by one; the ticket's text expected none, and this
// test pins main's rule until the maintainer settles it.
func TestAccCrowdLoginAfterLDAPRefusal(t *testing.T) {
	ep := containertest.OpenLDAP(t)
	accesstest.SeedDirectory(t, ep)
	forBackends(t, func(t *testing.T, backend string) {
		w := openCrowdLogin(t, backend, false, func(o *app.RuntimeOptions) { o.LDAPRootCAs = ep.CA })
		ldapCall(t, w.h, http.MethodPost, "/access/api/v1/ldap/settings", w.token,
			ldapBody(ep, "corp", ep.TLSURL(ep.BaseDN), nil), http.StatusCreated)
		w.crowdSettings(nil)
		if err := w.rt.Store.Users().Create(t.Context(), accesstest.User{Name: "alice", Realm: "ldap"}); err != nil {
			t.Fatal(err)
		}
		w.model.Fault(accesstest.CrowdDown)
		w.call(http.MethodGet, crowdFile, basic("alice", "neither-ldap-nor-crowd"), "", http.StatusUnauthorized)
		if n := w.user("alice").FailedLogins; n != 1 {
			t.Fatalf("an LDAP refusal before an unavailable Crowd counted %d failures, want 1", n)
		}
	})
}

// TestAccCrowdLoginInternalPasswordDefault runs against the Crowd model and
// reads the switch with an administrator token, never Basic. Enabling Crowd
// through REST or the descriptor with the switch unwritten turns it off,
// and the next internal Basic login is refused without a restart; disabling
// Crowd with nothing else enabled lets the next internal login turn it back
// on; disabling or deleting the last LDAP connection while Crowd is enabled
// leaves it off; and a switch written beforehand is never changed.
func TestAccCrowdLoginInternalPasswordDefault(t *testing.T) {
	cases := map[string]func(t *testing.T, w *crowdLogin){
		"rest_enable": func(t *testing.T, w *crowdLogin) {
			w.call(http.MethodGet, crowdFile, admin, "", http.StatusOK)
			w.crowdSettings(nil)
			if w.internalPasswords() {
				t.Fatal("enabling Crowd left internal passwords on")
			}
			w.call(http.MethodGet, crowdFile, admin, "", http.StatusUnauthorized)
		},
		"descriptor_enable": func(t *testing.T, w *crowdLogin) {
			w.call(http.MethodGet, crowdFile, admin, "", http.StatusOK)
			yaml := "security:\n  crowdSettings:\n    enableIntegration: true\n    serverUrl: " + w.model.URL() +
				"\n    applicationName: " + crowdAppName + "\n    password: " + crowdSecret + "\n"
			w.call(http.MethodPatch, "/artifactory/api/system/configuration",
				map[string]string{"Authorization": w.token["Authorization"], "Content-Type": "application/yaml"}, yaml,
				http.StatusOK)
			if w.internalPasswords() {
				t.Fatal("enabling Crowd through the descriptor left internal passwords on")
			}
			w.call(http.MethodGet, crowdFile, admin, "", http.StatusUnauthorized)
		},
		"disable": func(t *testing.T, w *crowdLogin) {
			w.crowdSettings(nil)
			w.crowdSettings(map[string]any{"enable_integration": false})
			if w.internalPasswords() {
				t.Fatal("disabling Crowd wrote the switch")
			}
			w.call(http.MethodGet, crowdFile, admin, "", http.StatusOK)
			if !w.internalPasswords() {
				t.Fatal("an internal login with nothing enabled left the switch off")
			}
		},
		"ldap_disable": func(t *testing.T, w *crowdLogin) {
			ldapCall(t, w.h, http.MethodPost, ldapSettingsPath, w.token, unreachableLDAP(true), http.StatusCreated)
			w.crowdSettings(nil)
			ldapCall(t, w.h, http.MethodPut, ldapSettingsPath, w.token, unreachableLDAP(false), http.StatusOK)
			if w.internalPasswords() {
				t.Fatal("disabling the last LDAP connection under Crowd turned internal passwords on")
			}
		},
		"ldap_delete": func(t *testing.T, w *crowdLogin) {
			ldapCall(t, w.h, http.MethodPost, ldapSettingsPath, w.token, unreachableLDAP(true), http.StatusCreated)
			w.crowdSettings(nil)
			ldapCall(t, w.h, http.MethodDelete, ldapSettingsPath+"/corp", w.token, "", http.StatusNoContent)
			if w.internalPasswords() {
				t.Fatal("deleting the last LDAP connection under Crowd turned internal passwords on")
			}
		},
		"written": func(t *testing.T, w *crowdLogin) {
			w.setInternalPasswords(true)
			w.crowdSettings(nil)
			if !w.internalPasswords() {
				t.Fatal("enabling Crowd overwrote a written switch")
			}
			w.call(http.MethodGet, crowdFile, admin, "", http.StatusOK)
		},
	}
	for name, run := range cases {
		t.Run(name, func(t *testing.T) {
			forBackends(t, func(t *testing.T, backend string) { run(t, openCrowdLogin(t, backend, false)) })
		})
	}
}

// unreachableLDAP is an LDAP connection nothing listens for: enabling and
// disabling it moves the internal password switch without a directory.
func unreachableLDAP(enabled bool) string {
	b, _ := json.Marshal(map[string]any{
		"key": "corp", "ldap_url": "ldap://127.0.0.1:1/dc=example,dc=org", "user_dn_pattern": "uid={0},ou=people",
		"enabled": enabled,
	})
	return string(b)
}

// TestAccCrowdLoginTLS runs against the Crowd model over TLS: its own CA is
// not trusted by default, so a Crowd user is refused as unavailable, and
// RuntimeOptions.CrowdRootCAs makes it trusted.
func TestAccCrowdLoginTLS(t *testing.T) {
	forBackends(t, func(t *testing.T, backend string) {
		for _, untrusted := range []bool{true, false} {
			w := openCrowdLogin(t, backend, untrusted)
			w.crowdSettings(nil)
			want := http.StatusOK
			if untrusted {
				want = http.StatusUnauthorized
			}
			w.call(http.MethodGet, crowdFile, w.crowdUser("alice"), "", want)
			if untrusted && w.model.Calls("authentication") != 0 {
				t.Fatal("a request reached the model past an untrusted certificate")
			}
		}
	})
}
