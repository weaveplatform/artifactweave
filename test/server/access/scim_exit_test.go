package access_test

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
)

// Exit criterion 1 of P22, with both of its bounds: a user is provisioned by a
// scripted provisioning client, assigned to a group, signs in through the one
// external provider designated for provisioned users and uses a token; a
// removal from the group ends the group's access at the user's next request
// and deletes no token (owner decision 45); a deactivation deletes the tokens
// and ends the sessions, so every credential is refused from the next
// request (owner decision 37, ruling R14). The clients replay what Okta and
// Microsoft document and are neither of them (owner decision 38).
//
// Neither bound is met by waiting: between a write and the request that proves
// its effect the test does nothing but send that request.

const (
	exitGroup      = scimcPrefix + "readers"
	exitGroupRepo  = scimcPrefix + "group-local"
	exitDirectRepo = scimcPrefix + "direct-local"
	exitGroupFile  = "/artifactory/" + exitGroupRepo + "/ops/read.txt"
	exitDirectFile = "/artifactory/" + exitDirectRepo + "/ops/read.txt"
	// exitRefusal is what an external sign-in the server refuses is answered:
	// the approval page's 400, not a 401 page.
	exitRefusal = `{"error":"approval_unavailable"}`
)

// exitWorld is a SAML world with two enabled SAML settings, corp on the
// model's Primary and other on its second entity, neither syncing groups, and
// a scripted provisioning client's token.
type exitWorld struct {
	*samlWorld
	srv *httptest.Server
	// token is the provisioning token: scopes system:identities:r, w and d.
	token string
	// otherClient trusts the second entity's certificate alone.
	otherClient *http.Client
}

// newExitWorld builds the world. designated sets scim.sign_in_provider to
// saml:corp, application configuration read at start (owner decision 52).
func newExitWorld(t *testing.T, backend string, designated bool) *exitWorld {
	t.Helper()
	var tune []func(*samlWorld)
	if designated {
		tune = append(tune, func(w *samlWorld) { w.cfg.SCIM.SignInProvider = "saml:corp" })
	}
	w := newSAMLWorld(t, backend, tune...)
	x := &exitWorld{samlWorld: w}

	// corp is the designated provider; neither setting syncs groups, so the
	// groups attribute alice() carries puts nobody in a group.
	p := w.plan("corp")
	p.SyncGroups = false
	w.create(p)
	w.trust("corp")
	// other is the second enabled provider, on the model's second entity: a
	// SAML entity and not an OAuth model, because samlWorld passes no OAuth
	// roots to the runtime.
	o := w.plan("other")
	o.SyncGroups = false
	o.LoginURL, o.Certificate, o.ServiceProviderName = w.idp.Other.SSOURL(), w.idp.Other.Certificate(), w.idp.Other.EntityID()
	w.create(o)
	md := w.call(http.MethodGet, samlMetadata+"other", "", nil)
	if md.Code != http.StatusOK {
		t.Fatal("metadata of other", md.Code, md.Body)
	}
	if err := w.idp.Other.Trust(md.Body.Bytes()); err != nil {
		t.Fatal(err)
	}
	tr := http.DefaultTransport.(*http.Transport).Clone() //nolint:forcetypeassert // the standard library's
	tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: w.idp.Other.CertPool()}
	x.otherClient = &http.Client{Transport: tr}

	// The repositories no fixture uses, each holding the file the reads ask
	// for. The seeded Anything permission lets the readers group, which every
	// new user joins, read every repository, so the group's grant could
	// never be what a read depends on; it goes, as scim_linking_test.go's
	// grantOnly removes it.
	ctx := t.Context()
	if err := w.rt.Store.Permissions().Delete(ctx, "Anything"); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{exitGroupRepo, exitDirectRepo} {
		if err := w.rt.Store.Repos().Create(ctx, *repo.Defaults(&repo.Config{Key: key, Class: repo.Local})); err != nil {
			t.Fatal(err)
		}
		ldapCall(t, w.h, http.MethodPut, "/artifactory/"+key+"/ops/read.txt", w.admin, "for "+key, http.StatusCreated)
	}

	ldapCall(t, w.h, http.MethodPost, "/access/api/v2/users", w.admin,
		`{"username":"`+scimcProvisioner+`","email":"`+scimcProvisioner+`@scimq.example","password":"Scimq-provisioner-pass-1"}`, http.StatusCreated)
	minted := decodeObject(t, ldapCall(t, w.h, http.MethodPost, "/access/api/v1/tokens", w.admin,
		`{"username":"`+scimcProvisioner+`","scope":"system:identities:r,w,d","expires_in":3600}`, http.StatusOK))
	x.token, _ = minted["access_token"].(string)
	if x.token == "" {
		t.Fatalf("no provisioning token: %v", minted)
	}
	// The clients need a URL; the browser and token requests keep using
	// w.call and the ssoBrowser helpers on w.h.
	x.srv = httptest.NewServer(w.h)
	t.Cleanup(x.srv.Close)
	return x
}

// client is the scripted client of provider, "okta" or "entra", sending with
// the provisioning token and failing t.
func (x *exitWorld) client(t *testing.T, provider string) (c *accesstest.SCIMClient, users, groups []accesstest.SCIMStep) {
	t.Helper()
	if provider == "entra" {
		return accesstest.NewEntraSCIM(t, x.srv.URL, x.token, x.srv.Client()), accesstest.EntraUserSteps(), accesstest.EntraGroupSteps()
	}
	return accesstest.NewOktaSCIM(t, x.srv.URL, x.token, x.srv.Client()), accesstest.OktaUserSteps(), accesstest.OktaGroupSteps()
}

// permit stores a permission that grants read on the named repositories.
func (x *exitWorld) permit(t *testing.T, name string, grants accesstest.Grants, repos ...string) {
	t.Helper()
	targets := map[string]accesstest.Target{}
	for _, key := range repos {
		targets[key] = accesstest.Target{Include: []string{"**"}}
	}
	if err := x.rt.Store.Permissions().Create(t.Context(), accesstest.Permission{
		Name:      name,
		Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {Actions: grants, Targets: targets}},
	}); err != nil {
		t.Fatal(err)
	}
}

// grantDirect gives user read on exitDirectRepo and on npm-login, which an
// approval is refused without seeing.
func (x *exitWorld) grantDirect(t *testing.T, user string) {
	t.Helper()
	x.permit(t, "scimq-direct-read-"+user, accesstest.Grants{Users: map[string]api.Actions{user: api.ActionRead}}, exitDirectRepo, "npm-login")
}

// sub runs fn as a sequential subtest named name, in which the world and each
// of browsers report to the subtest, and restores them afterwards.
func (x *exitWorld) sub(t *testing.T, name string, browsers []*ssoBrowser, fn func(t *testing.T)) bool {
	t.Helper()
	return t.Run(name, func(sub *testing.T) {
		parent, old := x.samlWorld.t, make([]*testing.T, len(browsers))
		x.samlWorld.t = sub
		for i, b := range browsers {
			old[i], b.t = b.t, sub
		}
		defer func() {
			x.samlWorld.t = parent
			for i, b := range browsers {
				b.t = old[i]
			}
		}()
		fn(sub)
	})
}

// exitSend sends the provider's step and fails unless it answers want.
func exitSend(t *testing.T, c *accesstest.SCIMClient, steps []accesstest.SCIMStep, name string, vars map[string]string, want int) accesstest.SCIMAnswer {
	t.Helper()
	step, ok := accesstest.SCIMStepNamed(steps, name)
	if !ok {
		t.Fatalf("the sequence has no %s step", name)
	}
	a := c.Do(step, vars)
	if a.Status != want {
		t.Fatalf("%s: %d, want %d: %s", name, a.Status, want, a.Body)
	}
	return a
}

// provision sends a provider's user lookup, create and read for name, as a
// client does before it assigns the user anything.
func exitProvision(t *testing.T, c *accesstest.SCIMClient, users []accesstest.SCIMStep, name string) {
	t.Helper()
	vars := scimcVars("user", name, "email", name+"@scimq.example")
	list := decodeObject(t, string(exitSend(t, c, users, "lookup", vars, http.StatusOK).Body))
	if total, _ := list["totalResults"].(float64); total != 0 {
		t.Fatalf("%s exists before its create: %v", name, list)
	}
	exitSend(t, c, users, "create", vars, http.StatusCreated)
	if got := decodeObject(t, string(exitSend(t, c, users, "read", vars, http.StatusOK).Body)); got["id"] != name || got["active"] != true {
		t.Fatalf("read %s: %v", name, got)
	}
}

// refusedSignIn fails unless rec is the refusal an external sign-in the
// server will not admit is answered with, and nothing signs b in.
func (x *exitWorld) refusedSignIn(t *testing.T, what string, b *ssoBrowser, rec *httptest.ResponseRecorder, name string) {
	t.Helper()
	if rec.Code != http.StatusBadRequest || strings.TrimSpace(rec.Body.String()) != exitRefusal {
		t.Fatalf("%s: the callback answered %d %s, want 400 %s", what, rec.Code, rec.Body, exitRefusal)
	}
	if signedInAs((&ssoWorld{t: t, h: x.h}).tab(b), name) {
		t.Fatalf("%s: the browser holds a session", what)
	}
}

// pending fails unless name is exactly as SCIM left it: pending, never
// logged in, no failure counted, still enabled and without a subject under
// any of the providers.
func (x *exitWorld) pending(t *testing.T, what, name string) {
	t.Helper()
	u, err := x.rt.Store.Users().Get(t.Context(), name)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	if !u.SignInPending || !u.LastLoggedIn.IsZero() || u.FailedLogins != 0 || u.Status != accesstest.UserEnabled || u.Realm != "internal" {
		t.Fatalf("%s: the user changed: %+v", what, u)
	}
	for _, provider := range []string{"saml:corp", "saml:other"} {
		if s, err := x.rt.Store.ExternalSubjects().Subject(t.Context(), provider, name); err == nil && s != "" {
			t.Fatalf("%s: a subject is bound under %s: %q", what, provider, s)
		}
	}
}

// reads is the status of a GET of file with the token.
func (x *exitWorld) read(t *testing.T, file, token string) int {
	t.Helper()
	return do(t, x.h, http.MethodGet, file, bearerAuth(token), "").Code
}

func (x *exitWorld) noTokenInLog(t *testing.T) {
	t.Helper()
	for _, secret := range []string{x.token, strings.TrimPrefix(x.admin["Authorization"], "Bearer ")} {
		if strings.Contains(x.log.String(), secret) {
			t.Error("the server log holds a token of the test")
		}
	}
}

// TestAccSCIMExitProvisionToDeactivate is exit criterion 1 (see the file's
// comment), once per backend with each scripted provider on its own world, and
// then the deletion and the unset setting. Okta documents no user delete, so
// the deletion is replayed by Entra's.
func TestAccSCIMExitProvisionToDeactivate(t *testing.T) {
	forBackends(t, func(t *testing.T, backend string) {
		for _, provider := range []string{"okta", "entra"} {
			t.Run(provider, func(t *testing.T) { exitScenario(t, backend, provider) })
		}
		t.Run("delete", func(t *testing.T) { exitDelete(t, backend) })
		t.Run("unset", func(t *testing.T) { exitUnset(t, backend) })
	})
}

func exitScenario(t *testing.T, backend, provider string) {
	x := newExitWorld(t, backend, true)
	w := x.samlWorld
	c, users, groups := x.client(t, provider)

	// 1. The client provisions alice, erin and frank, a group, and alice's
	// membership of it; alice's token reads what the group grants.
	exitProvision(t, c, users, "alice")
	for _, name := range []string{"scimq-erin", "scimq-frank"} {
		exitSend(t, c, users, "create", scimcVars("user", name, "email", name+"@scimq.example"), http.StatusCreated)
	}
	exitSend(t, c, groups, "create", scimcVars("group", exitGroup), http.StatusCreated)
	exitSend(t, c, groups, "add-member", scimcVars("group", exitGroup, "member", "alice"), http.StatusNoContent)
	x.permit(t, "scimq-group-read", accesstest.Grants{Groups: map[string]api.Actions{exitGroup: api.ActionRead}}, exitGroupRepo)
	x.grantDirect(t, "alice")

	// 2. Before alice has ever signed in, the second provider asserting her
	// name is refused and stores nothing (owner decision 47).
	x.sub(t, "other-provider", nil, func(t *testing.T) {
		b0 := w.browser()
		b0.open()
		choice := b0.post(b0.page, url.Values{"action": {"sso"}, "provider": {"saml:other"}})
		location := choice.Header().Get("Location")
		if choice.Code != http.StatusSeeOther || !strings.HasPrefix(location, w.idp.Other.SSOURL()+"?") {
			t.Fatal("sign-in choice", choice.Code, choice.Header(), choice.Body)
		}
		w.idp.Other.Queue(alice())
		answer, err := w.idp.Other.SignIn(t.Context(), x.otherClient, location)
		if err != nil {
			t.Fatal("IdP", err)
		}
		x.refusedSignIn(t, "other", b0, w.acs(b0, "other", answer), "alice")
		x.pending(t, "after the second provider's refusal", "alice")
	})

	// 3. alice signs in through the designated setting, and her approved npm
	// login is her token. The stored user is still the one SCIM created.
	b := w.browser()
	w.samlSignIn(b, "corp", "alice", alice())
	raw := approveAndRedeem(t, b)
	u, err := w.rt.Store.Users().Get(t.Context(), "alice")
	if err != nil || u.SignInPending || len(u.PasswordHash) != 0 || !u.InternalPasswordDisabled || u.Realm != "internal" || u.LastLoggedIn.IsZero() {
		t.Fatalf("after the first sign-in alice is %+v (%v)", u, err)
	}

	// 4. The token reads what the group grants and what she is granted
	// directly. A second browser signs in the same way and is left
	// unapproved: its approval is pending.
	if g, d := x.read(t, exitGroupFile, raw), x.read(t, exitDirectFile, raw); g != http.StatusOK || d != http.StatusOK {
		t.Fatalf("the token reads %d from the group's repository and %d from the direct one, want 200 and 200", g, d)
	}
	// What a user who holds neither grant is answered, for the read that
	// the group's grant alone allows.
	erin := decodeObject(t, ldapCall(t, w.h, http.MethodPost, "/access/api/v1/tokens", w.admin,
		`{"username":"scimq-erin","scope":"applied-permissions/user","expires_in":3600}`, http.StatusOK))
	control, _ := erin["access_token"].(string)
	never := x.read(t, exitGroupFile, control)
	if never == http.StatusOK || never == http.StatusUnauthorized {
		t.Fatalf("a user without the group's grant reads %d", never)
	}
	b2 := w.browser()
	w.samlSignIn(b2, "corp", "alice", alice())

	// 5. A removal from the group ends the group's access on the next
	// request, deletes no token and ends no session (owner decision 45).
	ok := x.sub(t, "membership", []*ssoBrowser{b, b2}, func(t *testing.T) {
		c, _, groups := x.client(t, provider)
		member := func(step, what string, want int) {
			t.Helper()
			exitSend(t, c, groups, step, scimcVars("group", exitGroup, "member", "alice"), http.StatusNoContent)
			if got := x.read(t, exitGroupFile, raw); got != want {
				t.Fatalf("%s: the group's repository answers %d, want %d", what, got, want)
			}
			if got := x.read(t, exitDirectFile, raw); got != http.StatusOK {
				t.Fatalf("%s: the direct grant answers %d, want 200", what, got)
			}
			if got := x.read(t, revProbe, raw); got != http.StatusOK {
				t.Fatalf("%s: the token no longer authenticates: %d", what, got)
			}
		}
		member("remove-member", "after the removal", never)
		if !w.approves(b) {
			t.Fatal("the removal ended the browser session")
		}
		member("add-member", "after the member is added again", http.StatusOK)
		// A replace that does not name alice removes her again. Entra
		// documents no replace-members step, so there the documented steps
		// that reach the same list are used: add each of the two, remove
		// alice.
		if _, has := accesstest.SCIMStepNamed(groups, accesstest.SCIMReplaceMembers); has {
			exitSend(t, c, groups, "replace-members", scimcVars("group", exitGroup, "member", "scimq-erin", "member2", "scimq-frank"), http.StatusNoContent)
		} else {
			exitSend(t, c, groups, "add-member", scimcVars("group", exitGroup, "member", "scimq-erin"), http.StatusNoContent)
			exitSend(t, c, groups, "add-member", scimcVars("group", exitGroup, "member", "scimq-frank"), http.StatusNoContent)
			exitSend(t, c, groups, "remove-member", scimcVars("group", exitGroup, "member", "alice"), http.StatusNoContent)
		}
		if got := x.read(t, exitGroupFile, raw); got != never {
			t.Fatalf("after the replace the group's repository answers %d, want %d", got, never)
		}
		if got := x.read(t, exitDirectFile, raw); got != http.StatusOK {
			t.Fatalf("after the replace the direct grant answers %d, want 200", got)
		}
		// Back in the group for the next step.
		member("add-member", "after the last add", http.StatusOK)
	})
	if !ok {
		return
	}

	// 6. A deactivation deletes the tokens and ends the sessions and pending
	// approvals in the write: the very next request of each is refused.
	ok = x.sub(t, "deactivate", []*ssoBrowser{b, b2}, func(t *testing.T) {
		c, users, _ := x.client(t, provider)
		exitSend(t, c, users, "deactivate", scimcVars("user", "alice"), http.StatusOK)
		for _, file := range []string{exitGroupFile, exitDirectFile} {
			if got := x.read(t, file, raw); got != http.StatusUnauthorized {
				t.Errorf("the token answers %d on %s, want 401", got, file)
			}
		}
		if w.approves(b) {
			t.Error("the first browser's session still signs an approval in")
		}
		if rec := b2.approve(); rec.Code == http.StatusOK {
			t.Errorf("the pending approval was approved: %s", rec.Body)
		}
		if _, token := b2.redeem(); token != "" {
			t.Error("the pending approval gave a token")
		}
		if signedInAs(b2, "alice") {
			t.Error("the pending approval is still signed in")
		}
		b3 := w.browser()
		answer := w.samlChoose(b3, "corp", alice())
		x.refusedSignIn(t, "a new sign-in", b3, w.acs(b3, "corp", answer), "alice")
		if w.approves(b3) {
			t.Error("a new sign-in of the deactivated user was admitted")
		}
	})
	if !ok {
		return
	}

	// 7. A reactivation lets alice sign in again and restores no token.
	x.sub(t, "reactivate", nil, func(t *testing.T) {
		c, users, _ := x.client(t, provider)
		exitSend(t, c, users, "reactivate", scimcVars("user", "alice"), http.StatusOK)
		b4 := w.browser()
		w.samlSignIn(b4, "corp", "alice", alice())
		if got := x.read(t, exitDirectFile, raw); got != http.StatusUnauthorized {
			t.Errorf("the old token answers %d after the reactivation, want 401", got)
		}
	})
	x.noTokenInLog(t)
}

// exitDelete: after a user's deletion by a scripted client, the token, the
// browser session and the pending approval are each refused on the next
// request. Okta documents no user delete, so Entra's is replayed.
func exitDelete(t *testing.T, backend string) {
	const dana = scimcPrefix + "dana"
	x := newExitWorld(t, backend, true)
	w := x.samlWorld
	c, users, _ := x.client(t, "entra")
	exitProvision(t, c, users, dana)
	x.grantDirect(t, dana)
	id := accesstest.SAMLIdentity{
		NameID: dana, Format: "urn:oasis:names:tc:SAML:1.1:nameid-format:unspecified",
		Attributes: map[string][]string{"mail": {dana + "@scimq.example"}},
	}
	b := w.browser()
	w.samlSignIn(b, "corp", dana, id)
	raw := approveAndRedeem(t, b)
	if got := x.read(t, exitDirectFile, raw); got != http.StatusOK {
		t.Fatalf("the token reads %d from the direct repository, want 200", got)
	}
	b2 := w.browser()
	w.samlSignIn(b2, "corp", dana, id)

	exitSend(t, c, users, "delete", scimcVars("user", dana), http.StatusNoContent)
	if got := x.read(t, exitDirectFile, raw); got != http.StatusUnauthorized {
		t.Errorf("the token answers %d after the delete, want 401", got)
	}
	if signedInAs((&ssoWorld{t: t, h: w.h}).tab(b), dana) {
		t.Error("the browser session still signs an approval in")
	}
	if rec := b2.approve(); rec.Code == http.StatusOK {
		t.Errorf("the pending approval was approved: %s", rec.Body)
	}
	if _, token := b2.redeem(); token != "" {
		t.Error("the pending approval gave a token")
	}
	w.noUser(dana)
	x.noTokenInLog(t)
}

// exitUnset (owner decision 47): while scim.sign_in_provider is unset, no
// provider may link a provisioned user, the one that would have been
// designated included.
func exitUnset(t *testing.T, backend string) {
	x := newExitWorld(t, backend, false)
	w := x.samlWorld
	c, users, _ := x.client(t, "okta")
	exitSend(t, c, users, "create", scimcVars("user", "alice", "email", "alice@scimq.example"), http.StatusCreated)
	b := w.browser()
	answer := w.samlChoose(b, "corp", alice())
	x.refusedSignIn(t, "corp with the setting unset", b, w.acs(b, "corp", answer), "alice")
	if w.approves(b) {
		t.Error("a provisioned user was admitted with the setting unset")
	}
	x.pending(t, "after the refusal", "alice")
	x.noTokenInLog(t)
}
