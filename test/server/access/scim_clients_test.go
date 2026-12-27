package access_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

// The scripted Okta and Entra provisioning clients (P22 QUA-01, research 45
// "Provisioning clients") against the assembled server, on SQLite and on
// PostgreSQL. A scripted client replays what a provider documents; it is
// neither Okta nor Microsoft Entra ID, and nothing here shows the server was
// run with either service (owner decision 38).
//
// Every name a test creates starts "scimq-", which no other fixture of the
// package uses, and holds the provider's name, so the two providers share one
// world per backend without meeting. A step a provider does not document is
// never sent in another's form and never skipped silently: the test logs the
// step and the provider.

const (
	scimcPrefix = "scimq-"
	// scimcProvisioner is the user the provisioning tokens are minted for.
	scimcProvisioner = scimcPrefix + "provisioner"
	// scimcPath is the part of a logged request line every SCIM request
	// shares.
	scimcPath = "/access/api/v1/scim/v2/"
)

// scimcWorld is a runtime over one backend, served over HTTP for the scripted
// clients, with the administrator's token and the provisioning token.
type scimcWorld struct {
	rt  *harness.Runtime
	h   http.Handler
	srv *httptest.Server
	log *lockedBuffer
	// admin is the administrator's token, minted with Basic credentials as
	// the SAML worlds mint theirs.
	admin map[string]string
	// token is the provisioning token: scopes system:identities:r, w and d.
	token string
	// secrets are every token the world minted, for the log scan.
	secrets []string
}

// newSCIMClientWorld opens the runtime as serve opens it, logging JSON to
// a buffer at debug level so each request is logged (harness.OpenApp takes no
// logger), serves a router built with the same logger, and mints the
// administrator's token and the provisioning token.
func newSCIMClientWorld(t *testing.T, backend string) *scimcWorld {
	t.Helper()
	log := &lockedBuffer{}
	logger := slog.New(slog.NewJSONHandler(log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	rt := harness.OpenAppLogged(t, ldapWorldConfig(t, backend), harness.AppOptions(), logger)
	t.Cleanup(func() { _ = rt.Close(context.Background()) })
	h := harness.Router(harness.Config{
		Store: rt.Store, Auth: rt.Auth, Tokens: rt.Tokens, Blobs: rt.Blobs, Keys: rt.Keys, LDAP: rt.LDAP,
		AllowBasicAuthTokens: true, Logger: logger,
	})
	// The clients need a URL, so the router is served; the server closes
	// before the runtime does.
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	w := &scimcWorld{rt: rt, h: h, srv: srv, log: log}
	minted := decodeObject(t, ldapCall(t, h, http.MethodPost, "/access/api/v1/tokens", basic("admin", "pw"),
		`{"scope":"applied-permissions/admin"}`, http.StatusOK))
	secret, _ := minted["access_token"].(string)
	if secret == "" {
		t.Fatalf("no administrator token: %v", minted)
	}
	w.secrets = append(w.secrets, secret)
	w.admin = bearerAuth(secret)
	ldapCall(t, h, http.MethodPost, "/access/api/v2/users", w.admin,
		`{"username":"`+scimcProvisioner+`","email":"`+scimcProvisioner+`@scimq.example","password":"Scimq-provisioner-pass-1"}`,
		http.StatusCreated)
	w.token = w.mint(t, "system:identities:r,w,d")
	return w
}

// mint returns a token of the provisioning user with exactly scope, given by
// the token service.
func (w *scimcWorld) mint(t *testing.T, scope string) string {
	t.Helper()
	minted := decodeObject(t, ldapCall(t, w.h, http.MethodPost, "/access/api/v1/tokens", w.admin,
		`{"username":"`+scimcProvisioner+`","scope":"`+scope+`","expires_in":3600}`, http.StatusOK))
	secret, _ := minted["access_token"].(string)
	if secret == "" {
		t.Fatalf("no token for scope %s: %v", scope, minted)
	}
	w.secrets = append(w.secrets, secret)
	return secret
}

// noSecrets fails if the server's log holds a token the world minted, and if
// it holds no SCIM request, which would make the scan prove nothing.
func (w *scimcWorld) noSecrets(t *testing.T) {
	t.Helper()
	lines := w.log.String()
	if !strings.Contains(lines, scimcPath) {
		t.Fatalf("no SCIM request was logged, so the scan proves nothing: %.300s", lines)
	}
	for _, secret := range w.secrets {
		if strings.Contains(lines, secret) {
			t.Errorf("the server log holds a token of the test")
		}
	}
}

func (w *scimcWorld) stored(t *testing.T, name string) accesstest.User {
	t.Helper()
	u, err := w.rt.Store.Users().Get(t.Context(), name)
	if err != nil {
		t.Fatalf("stored user %s: %v", name, err)
	}
	return u
}

func (w *scimcWorld) absent(t *testing.T, name string) {
	t.Helper()
	if u, err := w.rt.Store.Users().Get(t.Context(), name); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("user %s is stored (%v): %+v", name, err, u)
	}
}

func (w *scimcWorld) storedGroup(t *testing.T, name string) accesstest.Group {
	t.Helper()
	g, err := w.rt.Store.Groups().Get(t.Context(), name)
	if err != nil {
		t.Fatalf("stored group %s: %v", name, err)
	}
	return g
}

func (w *scimcWorld) noGroup(t *testing.T, name string) {
	t.Helper()
	if g, err := w.rt.Store.Groups().Get(t.Context(), name); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("group %s is stored (%v): %+v", name, err, g)
	}
}

// seed stores u directly, enabled and internal unless it says otherwise,
// with an address, which a SCIM write to a user that has none would refuse.
func (w *scimcWorld) seed(t *testing.T, u accesstest.User) {
	t.Helper()
	if u.Email == "" {
		u.Email = u.Name + "@scimq.example"
	}
	if u.Realm == "" {
		u.Realm = "internal"
	}
	if u.Status == "" {
		u.Status = accesstest.UserEnabled
	}
	if err := w.rt.Store.Users().Create(t.Context(), u); err != nil {
		t.Fatalf("seed %s: %v", u.Name, err)
	}
}

// newUsers creates ordinary users through the Access API.
func (w *scimcWorld) newUsers(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		ldapCall(t, w.h, http.MethodPost, "/access/api/v2/users", w.admin,
			fmt.Sprintf(`{"username":%q,"email":"%s@scimq.example","password":"Scimq-member-pass-1"}`, name, name), http.StatusCreated)
	}
}

// accessUser is the Access API's view of a user.
func (w *scimcWorld) accessUser(t *testing.T, name string) map[string]any {
	t.Helper()
	return decodeObject(t, ldapCall(t, w.h, http.MethodGet, "/access/api/v2/users/"+name, w.admin, "", http.StatusOK))
}

// accessGroup is the Access API's view of a group, and its members sorted.
func (w *scimcWorld) accessGroup(t *testing.T, name string) (view map[string]any, members []string) {
	t.Helper()
	view = decodeObject(t, ldapCall(t, w.h, http.MethodGet, "/access/api/v2/groups/"+name, w.admin, "", http.StatusOK))
	list, _ := view["members"].([]any)
	for _, m := range list {
		s, _ := m.(string)
		members = append(members, s)
	}
	slices.Sort(members)
	return view, members
}

// scimcProvider is one scripted provider: its client and its two sequences.
type scimcProvider struct {
	name          string
	client        func(testing.TB, string, string, *http.Client) *accesstest.SCIMClient
	users, groups []accesstest.SCIMStep
}

func scimcProviders() []scimcProvider {
	return []scimcProvider{
		{"okta", accesstest.NewOktaSCIM, accesstest.OktaUserSteps(), accesstest.OktaGroupSteps()},
		{"entra", accesstest.NewEntraSCIM, accesstest.EntraUserSteps(), accesstest.EntraGroupSteps()},
	}
}

// scimcSession is one provider's client in one subtest of a backend's world.
type scimcSession struct {
	*scimcWorld
	t *testing.T
	p scimcProvider
	// c sends with the provisioning token.
	c *accesstest.SCIMClient
}

// eachSCIMProvider runs run on each backend and, under it, once per provider
// as the subtests okta and entra, over one world per backend. When the
// providers are done the world's log is scanned for its tokens.
func eachSCIMProvider(t *testing.T, run func(t *testing.T, s *scimcSession)) {
	t.Helper()
	forBackends(t, func(t *testing.T, backend string) {
		w := newSCIMClientWorld(t, backend)
		for _, p := range scimcProviders() {
			t.Run(p.name, func(t *testing.T) {
				run(t, &scimcSession{scimcWorld: w, t: t, p: p, c: p.client(t, w.srv.URL, w.token, w.srv.Client())})
			})
		}
		w.noSecrets(t)
	})
}

// name is a name this provider's subtest creates.
func (s *scimcSession) name(what string) string { return scimcPrefix + s.p.name + "-" + what }

// send sends the provider's step of kind "user" or "group", and reports
// whether the provider documents it. A step it lacks is logged, never sent in
// another provider's form.
func (s *scimcSession) send(kind, step string, vars map[string]string) (accesstest.SCIMAnswer, bool) {
	s.t.Helper()
	steps := s.p.users
	if kind == "group" {
		steps = s.p.groups
	}
	found, ok := accesstest.SCIMStepNamed(steps, step)
	if !ok {
		s.t.Logf("%s documents no %s %s step (research 45, \"Provisioning clients\"): not sent", s.p.name, kind, step)
		return accesstest.SCIMAnswer{}, false
	}
	return s.c.Do(found, vars), true
}

// expect sends the step and fails unless it answers status. It returns the
// answer's body decoded, nil when it has none, and whether the step exists.
func (s *scimcSession) expect(kind, step string, vars map[string]string, status int) (map[string]any, bool) {
	s.t.Helper()
	a, ok := s.send(kind, step, vars)
	if !ok {
		return nil, false
	}
	if a.Status != status {
		s.t.Fatalf("%s %s %s: %d, want %d: %s", s.p.name, kind, step, a.Status, status, a.Body)
	}
	if len(a.Body) == 0 {
		return nil, true
	}
	if got := a.Header.Get("Content-Type"); got != "application/scim+json" {
		s.t.Errorf("%s %s %s: Content-Type %q, want application/scim+json", s.p.name, kind, step, got)
	}
	return decodeObject(s.t, string(a.Body)), true
}

// refuse sends the step and fails unless the server refuses it with status
// and the SCIM error body of research 45 SR-04.
func (s *scimcSession) refuse(kind, step string, vars map[string]string, status int, scimType string) bool {
	s.t.Helper()
	a, ok := s.send(kind, step, vars)
	if !ok {
		return false
	}
	scimcRefused(s.t, s.p.name+" "+kind+" "+step, a, status, scimType)
	return true
}

// scimcRefused asserts the SCIM error body: schemas, status as a string, a
// detail, and scimType exactly when one is given.
func scimcRefused(t *testing.T, what string, a accesstest.SCIMAnswer, status int, scimType string) {
	t.Helper()
	if a.Status != status || a.Header.Get("Content-Type") != "application/scim+json" {
		t.Errorf("%s: %d %q, want %d application/scim+json: %s", what, a.Status, a.Header.Get("Content-Type"), status, a.Body)
		return
	}
	got := decodeObject(t, string(a.Body))
	detail, _ := got["detail"].(string)
	want := map[string]any{
		"schemas": []any{"urn:ietf:params:scim:api:messages:2.0:Error"},
		"status":  fmt.Sprint(status),
		"detail":  detail,
	}
	if scimType != "" {
		want["scimType"] = scimType
	}
	if detail == "" || !reflect.DeepEqual(got, want) {
		t.Errorf("%s: body %v, want %v with a detail", what, got, want)
	}
}

// found is how many resources a lookup answer reports, and their ids.
func scimcFound(t *testing.T, list map[string]any) (int, []string) {
	t.Helper()
	total, _ := list["totalResults"].(float64)
	return int(total), scimNames(t, list)
}

func scimcVars(kv ...string) map[string]string {
	m := map[string]string{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return m
}

// userIs fails unless the stored user and the Access API's view of it agree
// on status ("enabled" or "disabled", which are also the Access API's words),
// the email, no password and the internal password switched off (owner
// decision 40).
func (s *scimcSession) userIs(what, name, status, email string) {
	s.t.Helper()
	u := s.stored(s.t, name)
	if string(u.Status) != status || u.Email != email || len(u.PasswordHash) != 0 || !u.InternalPasswordDisabled || u.Admin || u.Realm != "internal" {
		s.t.Errorf("%s: stored %s as %+v, want status %s and email %s, no password, internal password disabled", what, name, u, status, email)
	}
	view := s.accessUser(s.t, name)
	for field, want := range map[string]any{
		"username": name, "email": email, "status": status, "realm": "internal", "admin": false, "internal_password_disabled": true,
	} {
		if !reflect.DeepEqual(view[field], want) {
			s.t.Errorf("%s: the Access API shows %s = %v, want %v", what, field, view[field], want)
		}
	}
}

// TestAccSCIMClientUserLifecycle: each provider's user sequence is accepted,
// and after each write the Access API shows the stored state, so a step that
// answers 2xx and stores nothing fails. The created user has no password and
// the internal password off (owner decision 40). Okta documents no user delete,
// so its sequence ends with the reactivation.
func TestAccSCIMClientUserLifecycle(t *testing.T) {
	eachSCIMProvider(t, func(t *testing.T, s *scimcSession) {
		name := s.name("alice")
		first, second := name+"@scimq.example", name+".two@scimq.example"
		enabled, disabled := string(accesstest.UserEnabled), string(accesstest.UserDisabled)

		if list, _ := s.expect("user", "lookup", scimcVars("user", name), http.StatusOK); list != nil {
			if n, ids := scimcFound(t, list); n != 0 || len(ids) != 0 {
				t.Fatalf("before the create the lookup finds %v (%d)", ids, n)
			}
		}
		created, _ := s.expect("user", "create", scimcVars("user", name, "email", first), http.StatusCreated)
		if created["id"] != name || created["userName"] != name || created["active"] != true {
			t.Errorf("created: %v", created)
		}
		if _, has := created["password"]; has {
			t.Errorf("the created user carries a password: %v", created)
		}
		s.userIs("after create", name, enabled, first)

		list, _ := s.expect("user", "lookup", scimcVars("user", name), http.StatusOK)
		if n, ids := scimcFound(t, list); n != 1 || !slices.Equal(ids, []string{name}) {
			t.Errorf("after the create the lookup finds %v (%d)", ids, n)
		}
		read, _ := s.expect("user", "read", scimcVars("user", name), http.StatusOK)
		if read["id"] != name || read["active"] != true {
			t.Errorf("read: %v", read)
		}

		s.expect("user", "update", scimcVars("user", name, "email", second), http.StatusOK)
		s.userIs("after update", name, enabled, second)

		s.expect("user", "deactivate", scimcVars("user", name), http.StatusOK)
		s.userIs("after deactivate", name, disabled, second)
		if read, _ := s.expect("user", "read", scimcVars("user", name), http.StatusOK); read["active"] != false {
			t.Errorf("a deactivated user reads %v", read)
		}

		s.expect("user", "reactivate", scimcVars("user", name), http.StatusOK)
		s.userIs("after reactivate", name, enabled, second)

		if _, ok := s.expect("user", "delete", scimcVars("user", name), http.StatusNoContent); ok {
			s.absent(t, name)
			ldapCall(t, s.h, http.MethodGet, "/access/api/v2/users/"+name, s.admin, "", http.StatusNotFound)
			s.expect("user", "read", scimcVars("user", name), http.StatusNotFound)
			list, _ := s.expect("user", "lookup", scimcVars("user", name), http.StatusOK)
			if n, _ := scimcFound(t, list); n != 0 {
				t.Errorf("after the delete the lookup finds %d", n)
			}
		}
	})
}

// TestAccSCIMClientActiveMapping (owner decision 50): active reads false only
// for a disabled user; a reactivation enables a disabled user and leaves a
// locked one locked; a deactivation disables a locked user.
func TestAccSCIMClientActiveMapping(t *testing.T) {
	eachSCIMProvider(t, func(t *testing.T, s *scimcSession) {
		off, locked, invited := s.name("off"), s.name("locked"), s.name("invited")
		s.expect("user", "create", scimcVars("user", off, "email", off+"@scimq.example"), http.StatusCreated)
		s.seed(t, accesstest.User{Name: locked, Status: accesstest.UserLocked})
		s.seed(t, accesstest.User{Name: invited, Status: accesstest.UserInvited})
		s.expect("user", "deactivate", scimcVars("user", off), http.StatusOK)

		active := func(name string) any {
			t.Helper()
			list, _ := s.expect("user", "lookup", scimcVars("user", name), http.StatusOK)
			if n, _ := scimcFound(t, list); n != 1 {
				t.Fatalf("the lookup of %s finds %d", name, n)
			}
			resources, _ := list["Resources"].([]any)
			one, _ := resources[0].(map[string]any)
			return one["active"]
		}
		for name, want := range map[string]any{off: false, locked: true, invited: true} {
			if got := active(name); got != want {
				t.Errorf("the lookup of %s shows active %v, want %v", name, got, want)
			}
		}

		s.expect("user", "reactivate", scimcVars("user", off), http.StatusOK)
		if u := s.stored(t, off); u.Status != accesstest.UserEnabled {
			t.Errorf("a reactivated disabled user is stored %s", u.Status)
		}
		// The answer to an activation that changes nothing is the same 200
		// (research 45 SR-07), and the lock stays.
		s.expect("user", "reactivate", scimcVars("user", locked), http.StatusOK)
		if u := s.stored(t, locked); u.Status != accesstest.UserLocked {
			t.Errorf("a reactivated locked user is stored %s, want it still locked", u.Status)
		}
		s.expect("user", "reactivate", scimcVars("user", invited), http.StatusOK)
		if u := s.stored(t, invited); u.Status != accesstest.UserInvited {
			t.Errorf("a reactivated invited user is stored %s, want it still invited", u.Status)
		}
		s.expect("user", "deactivate", scimcVars("user", locked), http.StatusOK)
		if u := s.stored(t, locked); u.Status != accesstest.UserDisabled {
			t.Errorf("a deactivated locked user is stored %s", u.Status)
		}
		if got := active(locked); got != false {
			t.Errorf("the lookup of the deactivated locked user shows active %v", got)
		}
	})
}

// TestAccSCIMClientGroupPush: each provider's group sequence, with the Access
// API read after each write. The rename is refused (research 45 SR-05, the
// resource id is the name) and leaves the group's name and members as they
// were. Entra documents no replace-members, so its sequence has none.
func TestAccSCIMClientGroupPush(t *testing.T) {
	eachSCIMProvider(t, func(t *testing.T, s *scimcSession) {
		group, one, two := s.name("push"), s.name("one"), s.name("two")
		s.newUsers(t, one, two)

		if list, _ := s.expect("group", "lookup", scimcVars("group", group), http.StatusOK); list != nil {
			if n, ids := scimcFound(t, list); n != 0 || len(ids) != 0 {
				t.Fatalf("before the create the lookup finds %v (%d)", ids, n)
			}
		}
		created, _ := s.expect("group", "create", scimcVars("group", group), http.StatusCreated)
		if created["id"] != group || created["displayName"] != group {
			t.Errorf("created: %v", created)
		}
		view, members := s.accessGroup(t, group)
		if view["admin_privileges"] != false || view["auto_join"] != false || view["realm"] != "internal" || len(members) != 0 {
			t.Errorf("the created group reads %v", view)
		}
		list, _ := s.expect("group", "lookup", scimcVars("group", group), http.StatusOK)
		if n, ids := scimcFound(t, list); n != 1 || !slices.Equal(ids, []string{group}) {
			t.Errorf("after the create the lookup finds %v (%d)", ids, n)
		}

		members0 := func(what string, want ...string) {
			t.Helper()
			if _, got := s.accessGroup(t, group); !slices.Equal(got, want) {
				t.Errorf("%s: the Access API shows members %v, want %v", what, got, want)
			}
		}
		s.expect("group", "add-member", scimcVars("group", group, "member", one), http.StatusNoContent)
		members0("after add-member", one)
		s.expect("group", "remove-member", scimcVars("group", group, "member", one), http.StatusNoContent)
		members0("after remove-member")
		if _, ok := s.expect("group", "replace-members", scimcVars("group", group, "member", one, "member2", two), http.StatusNoContent); ok {
			members0("after replace-members", one, two)
		} else {
			s.expect("group", "add-member", scimcVars("group", group, "member", one), http.StatusNoContent)
			s.expect("group", "add-member", scimcVars("group", group, "member", two), http.StatusNoContent)
			members0("after one add-member each", one, two)
		}

		// The rename names an operation the server refuses, and changes
		// nothing: not the name, not the members.
		s.refuse("group", "rename", scimcVars("group", group), http.StatusBadRequest, "mutability")
		members0("after the refused rename", one, two)
		s.noGroup(t, group+"-renamed")
		ldapCall(t, s.h, http.MethodGet, "/access/api/v2/groups/"+group+"-renamed", s.admin, "", http.StatusNotFound)

		s.expect("group", "delete", scimcVars("group", group), http.StatusNoContent)
		s.noGroup(t, group)
		ldapCall(t, s.h, http.MethodGet, "/access/api/v2/groups/"+group, s.admin, "", http.StatusNotFound)
		list, _ = s.expect("group", "lookup", scimcVars("group", group), http.StatusOK)
		if n, _ := scimcFound(t, list); n != 0 {
			t.Errorf("after the delete the lookup finds %d", n)
		}
	})
}

// TestAccSCIMClientGroupIsAuthoritative (owner decision 42): a member an
// administrator added through the Access API is gone after the provider sets
// the group's members. Okta's replace-members sets the list; Entra documents
// no such step, so its client removes the administrator's member and adds the
// two others, one request each, which ends in the same list.
func TestAccSCIMClientGroupIsAuthoritative(t *testing.T) {
	eachSCIMProvider(t, func(t *testing.T, s *scimcSession) {
		group, carol, one, two := s.name("authoritative"), s.name("carol"), s.name("one"), s.name("two")
		s.newUsers(t, carol, one, two)
		s.expect("group", "create", scimcVars("group", group), http.StatusCreated)
		ldapCall(t, s.h, http.MethodPatch, "/access/api/v2/groups/"+group+"/members", s.admin,
			fmt.Sprintf(`{"add":[%q]}`, carol), http.StatusOK)
		if _, got := s.accessGroup(t, group); !slices.Equal(got, []string{carol}) {
			t.Fatalf("the administrator's member: %v", got)
		}
		if _, ok := s.expect("group", "replace-members", scimcVars("group", group, "member", one, "member2", two), http.StatusNoContent); !ok {
			s.expect("group", "remove-member", scimcVars("group", group, "member", carol), http.StatusNoContent)
			s.expect("group", "add-member", scimcVars("group", group, "member", one), http.StatusNoContent)
			s.expect("group", "add-member", scimcVars("group", group, "member", two), http.StatusNoContent)
		}
		if _, got := s.accessGroup(t, group); !slices.Equal(got, []string{one, two}) {
			t.Errorf("the members are %v, want exactly %v", got, []string{one, two})
		}
		if u := s.stored(t, carol); slices.Contains(u.Groups, group) {
			t.Errorf("%s is still in the group: %v", carol, u.Groups)
		}
	})
}

// TestAccSCIMClientRetries: every write step of both sequences is sent twice
// in a row. The second answer is what research 45 fixes for a replay: 409 for
// a create of a name that exists (owner decision 41), 404 for a delete of one
// that is gone, 400 again for the refused rename, and the same success for the
// rest. What is stored after the second send is what the first stored: one
// user, one group, no duplicate member.
func TestAccSCIMClientRetries(t *testing.T) {
	eachSCIMProvider(t, func(t *testing.T, s *scimcSession) {
		name, group, one, two := s.name("retry"), s.name("retry-group"), s.name("one"), s.name("two")
		email := name + "@scimq.example"
		s.newUsers(t, one, two)
		// twice sends a step two times in a row, and judges each answer.
		twice := func(kind, step string, vars map[string]string, first, second int, scimType string) {
			t.Helper()
			for i, want := range []int{first, second} {
				a, ok := s.send(kind, step, vars)
				if !ok {
					return
				}
				what := fmt.Sprintf("%s %s %s, send %d", s.p.name, kind, step, i+1)
				if want >= http.StatusBadRequest {
					scimcRefused(t, what, a, want, scimType)
				} else if a.Status != want {
					t.Fatalf("%s: %d, want %d: %s", what, a.Status, want, a.Body)
				}
			}
		}
		members := func(what string, want ...string) {
			t.Helper()
			if _, got := s.accessGroup(t, group); !slices.Equal(got, want) {
				t.Errorf("%s: the members are %v, want %v", what, got, want)
			}
		}

		twice("user", "create", scimcVars("user", name, "email", email), http.StatusCreated, http.StatusConflict, "uniqueness")
		for _, step := range []string{"update", "deactivate", "reactivate"} {
			twice("user", step, scimcVars("user", name, "email", email), http.StatusOK, http.StatusOK, "")
		}
		// One row: every user whose name starts as this one's is this one.
		list := scimOK(t, s.h, http.MethodGet, scimUsers+"?filter=userName%20sw%20%22"+name+"%22", bearerAuth(s.token), "", http.StatusOK)
		if ids := scimNames(t, list); !slices.Equal(ids, []string{name}) {
			t.Errorf("the users named like this one are %v after the replays, want [%s]", ids, name)
		}
		s.userIs("after the replays", name, string(accesstest.UserEnabled), email)

		twice("group", "create", scimcVars("group", group), http.StatusCreated, http.StatusConflict, "uniqueness")
		twice("group", "add-member", scimcVars("group", group, "member", one), http.StatusNoContent, http.StatusNoContent, "")
		members("after add-member twice", one)
		twice("group", "remove-member", scimcVars("group", group, "member", one), http.StatusNoContent, http.StatusNoContent, "")
		members("after remove-member twice")
		if _, ok := accesstest.SCIMStepNamed(s.p.groups, accesstest.SCIMReplaceMembers); ok {
			twice("group", "replace-members", scimcVars("group", group, "member", one, "member2", two),
				http.StatusNoContent, http.StatusNoContent, "")
		} else {
			// The documented steps that reach the same list.
			twice("group", "add-member", scimcVars("group", group, "member", one), http.StatusNoContent, http.StatusNoContent, "")
			twice("group", "add-member", scimcVars("group", group, "member", two), http.StatusNoContent, http.StatusNoContent, "")
		}
		members("after the member writes", one, two)
		twice("group", "rename", scimcVars("group", group), http.StatusBadRequest, http.StatusBadRequest, "mutability")
		members("after the refused renames", one, two)
		stored := slices.Clone(s.storedGroup(t, group).Members)
		slices.Sort(stored)
		if !slices.Equal(stored, slices.Compact(slices.Clone(stored))) {
			t.Errorf("the stored group holds a duplicate member: %v", stored)
		}
		twice("group", "delete", scimcVars("group", group), http.StatusNoContent, http.StatusNotFound, "")
		s.noGroup(t, group)

		if _, ok := accesstest.SCIMStepNamed(s.p.users, accesstest.SCIMDelete); ok {
			twice("user", "delete", scimcVars("user", name), http.StatusNoContent, http.StatusNotFound, "")
			s.absent(t, name)
		} else {
			t.Logf("%s documents no user delete: the user stays", s.p.name)
		}
	})
}

// TestAccSCIMClientPartialFailure: a member write that names a user nobody
// has is refused whole, with the answer research 45 SR-14 fixes: 400, scimType
// invalidValue. The stored member list is what it was, so it is exactly what
// the answer reports.
func TestAccSCIMClientPartialFailure(t *testing.T) {
	eachSCIMProvider(t, func(t *testing.T, s *scimcSession) {
		group, kept, existing, missing := s.name("partial"), s.name("kept"), s.name("existing"), s.name("nobody")
		s.newUsers(t, kept, existing)
		s.expect("group", "create", scimcVars("group", group), http.StatusCreated)
		s.expect("group", "add-member", scimcVars("group", group, "member", kept), http.StatusNoContent)

		// An existing member and a missing one, in one replace.
		if s.refuse("group", "replace-members", scimcVars("group", group, "member", existing, "member2", missing),
			http.StatusBadRequest, "invalidValue") {
			if _, got := s.accessGroup(t, group); !slices.Equal(got, []string{kept}) {
				t.Errorf("after the refused replace the members are %v, want [%s] as before", got, kept)
			}
		}
		// The missing user alone.
		s.refuse("group", "add-member", scimcVars("group", group, "member", missing), http.StatusBadRequest, "invalidValue")
		if _, got := s.accessGroup(t, group); !slices.Equal(got, []string{kept}) {
			t.Errorf("after the refused add the members are %v, want [%s] as before", got, kept)
		}
		s.absent(t, missing)
		if g := s.storedGroup(t, group); slices.Contains(g.Members, missing) || slices.Contains(g.Members, existing) {
			t.Errorf("the stored members are %v", g.Members)
		}
	})
}

// TestAccSCIMClientAdministratorRecovery (owner decision 41): the
// provisioning token's update, deactivate and delete are refused for the
// built-in admin and for a user who is an administrator through a group, and
// change nothing. A user the provisioning token deactivated is enabled again
// by the SCIM reactivation of a client holding the administrator's token: no
// Access route moves a user between enabled and disabled, so SCIM is the only
// path back.
func TestAccSCIMClientAdministratorRecovery(t *testing.T) {
	eachSCIMProvider(t, func(t *testing.T, s *scimcSession) {
		bosses := s.name("bosses")
		if err := s.rt.Store.Groups().Create(t.Context(), accesstest.Group{Name: bosses, AdminPrivileges: true}); err != nil {
			t.Fatal(err)
		}
		viaGroup, direct := s.name("via-group"), s.name("direct-admin")
		s.seed(t, accesstest.User{Name: viaGroup, Groups: []string{bosses}})
		s.seed(t, accesstest.User{Name: direct, Admin: true})
		for _, name := range []string{"admin", viaGroup, direct} {
			before := s.stored(t, name)
			for _, step := range []string{"update", "deactivate", "delete"} {
				s.refuse("user", step, scimcVars("user", name, "email", "taken@scimq.example"), http.StatusForbidden, "")
			}
			if after := s.stored(t, name); !reflect.DeepEqual(after, before) {
				t.Errorf("the refused writes changed %s:\n%+v\n%+v", name, before, after)
			}
			if got, _ := s.expect("user", "read", scimcVars("user", name), http.StatusOK); got["id"] != name {
				t.Errorf("read %s: %v", name, got)
			}
		}

		name := s.name("recovered")
		s.expect("user", "create", scimcVars("user", name, "email", name+"@scimq.example"), http.StatusCreated)
		s.expect("user", "deactivate", scimcVars("user", name), http.StatusOK)
		if u := s.stored(t, name); u.Status != accesstest.UserDisabled {
			t.Fatalf("after the deactivation: %s", u.Status)
		}
		// The administrator's token, not the provisioning one, sends the
		// provider's own reactivation step.
		adminToken := strings.TrimPrefix(s.admin["Authorization"], "Bearer ")
		recovery := s.p.client(t, s.srv.URL, adminToken, s.srv.Client())
		step, _ := accesstest.SCIMStepNamed(s.p.users, accesstest.SCIMReactivate)
		if a := recovery.Do(step, scimcVars("user", name)); a.Status != http.StatusOK {
			t.Fatalf("the administrator's reactivation: %d: %s", a.Status, a.Body)
		}
		if u := s.stored(t, name); u.Status != accesstest.UserEnabled {
			t.Errorf("after the administrator's reactivation: %s, want enabled", u.Status)
		}
	})
}

// TestAccSCIMClientAdministratorGroups (owner decisions 46 and 49, ruling
// R27): no step of either sequence writes a group with administrator
// privileges, its delete included, and none of its privilege, members or name
// changes. No documented step carries the privilege, so every group a
// sequence creates reads admin_privileges false. An administrator can be added
// to and removed from an ordinary group.
func TestAccSCIMClientAdministratorGroups(t *testing.T) {
	eachSCIMProvider(t, func(t *testing.T, s *scimcSession) {
		bosses, member := s.name("admin-group"), s.name("member")
		s.newUsers(t, member)
		if err := s.rt.Store.Groups().Create(t.Context(), accesstest.Group{Name: bosses, AdminPrivileges: true}); err != nil {
			t.Fatal(err)
		}
		before := s.storedGroup(t, bosses)
		for _, step := range []string{"add-member", "remove-member", "replace-members", "rename", "delete"} {
			s.refuse("group", step, scimcVars("group", bosses, "member", member, "member2", member), http.StatusForbidden, "")
		}
		after := s.storedGroup(t, bosses)
		if !after.AdminPrivileges || !reflect.DeepEqual(after, before) {
			t.Errorf("the refused writes changed the group:\n%+v\n%+v", before, after)
		}
		if view, members := s.accessGroup(t, bosses); view["admin_privileges"] != true || len(members) != len(before.Members) {
			t.Errorf("the Access API shows %v with members %v", view, members)
		}

		// A group a sequence creates is ordinary.
		made := s.name("made")
		s.expect("group", "create", scimcVars("group", made), http.StatusCreated)
		if view, _ := s.accessGroup(t, made); view["admin_privileges"] != false {
			t.Errorf("a created group reads %v", view)
		}

		// An administrator is a member of an ordinary group like any user.
		boss := s.name("boss")
		s.seed(t, accesstest.User{Name: boss, Admin: true})
		s.expect("group", "add-member", scimcVars("group", made, "member", boss), http.StatusNoContent)
		if _, got := s.accessGroup(t, made); !slices.Equal(got, []string{boss}) {
			t.Errorf("after adding an administrator the members are %v", got)
		}
		s.expect("group", "remove-member", scimcVars("group", made, "member", boss), http.StatusNoContent)
		if _, got := s.accessGroup(t, made); len(got) != 0 {
			t.Errorf("after removing the administrator the members are %v", got)
		}
		if u := s.stored(t, boss); !u.Admin {
			t.Error("the membership writes changed the administrator")
		}
	})
}

// TestAccSCIMClientScopes (ruling R1): a token holding system:identities:r
// alone reads, through the provider's lookups, and every write step is
// refused; one with r and w cannot delete; one with no SCIM scope is refused
// every step.
func TestAccSCIMClientScopes(t *testing.T) {
	eachSCIMProvider(t, func(t *testing.T, s *scimcSession) {
		name, group := s.name("scoped"), s.name("scoped-group")
		s.expect("user", "create", scimcVars("user", name, "email", name+"@scimq.example"), http.StatusCreated)
		s.expect("group", "create", scimcVars("group", group), http.StatusCreated)
		vars := scimcVars("user", name, "email", name+".two@scimq.example", "group", group, "member", name, "member2", name)

		withToken := func(scope string) *accesstest.SCIMClient {
			return s.p.client(t, s.srv.URL, s.mint(t, scope), s.srv.Client())
		}
		// each sends the named steps of a sequence with c and expects status
		// of every one: 200 for the reads, a refusal for the rest. A name the
		// provider has no step for is logged.
		each := func(c *accesstest.SCIMClient, kind string, steps []accesstest.SCIMStep, names []string, status int) {
			t.Helper()
			for _, n := range names {
				step, ok := accesstest.SCIMStepNamed(steps, n)
				if !ok {
					t.Logf("%s documents no %s %s step: not sent", s.p.name, kind, n)
					continue
				}
				a := c.Do(step, vars)
				if status == http.StatusOK {
					if a.Status != http.StatusOK {
						t.Errorf("%s %s %s with a read token: %d, want 200: %s", s.p.name, kind, n, a.Status, a.Body)
					}
					continue
				}
				scimcRefused(t, s.p.name+" "+kind+" "+n, a, status, "")
			}
		}
		writes := []string{"create", "update", "deactivate", "reactivate", "delete", "add-member", "remove-member", "replace-members", "rename"}

		readOnly := withToken("system:identities:r")
		each(readOnly, "user", s.p.users, []string{"lookup", "read"}, http.StatusOK)
		each(readOnly, "group", s.p.groups, []string{"lookup"}, http.StatusOK)
		each(readOnly, "user", s.p.users, writes, http.StatusForbidden)
		each(readOnly, "group", s.p.groups, writes, http.StatusForbidden)

		noDelete := withToken("system:identities:r,w")
		each(noDelete, "user", s.p.users, []string{"delete"}, http.StatusForbidden)
		each(noDelete, "group", s.p.groups, []string{"delete"}, http.StatusForbidden)

		none := withToken("applied-permissions/user")
		each(none, "user", s.p.users, append(slices.Clone(writes), "lookup", "read"), http.StatusForbidden)
		each(none, "group", s.p.groups, append(slices.Clone(writes), "lookup"), http.StatusForbidden)

		// Nothing the refused steps asked for happened.
		if u := s.stored(t, name); u.Status != accesstest.UserEnabled || u.Email != name+"@scimq.example" {
			t.Errorf("a refused write changed the user: %+v", u)
		}
		if g := s.storedGroup(t, group); len(g.Members) != 0 {
			t.Errorf("a refused write changed the group: %+v", g)
		}
	})
}
