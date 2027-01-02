package access_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/test/server/support/harness"
)

// What a SCIM deactivation, deletion and membership removal cut off, and
// when (research 45, "Deactivation, deletion and membership change", SR-40
// to SR-44). Every test runs the runtime as serve opens it, on SQLite and on
// PostgreSQL, and drives SCIM with a provisioning client's token.

const (
	revUser  = "rev-user"
	revOther = "rev-other"
	// revProbe answers 200 to any authenticated caller and 401 to a
	// credential that no longer authenticates; it needs no permission.
	revProbe     = "/artifactory/api/repositories"
	revPassword  = "Rev-user-pass-1"
	scimActivate = `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],` +
		`"Operations":[{"op":"replace","path":"active","value":true}]}`
)

// revCreds is every stored credential kind of one user.
type revCreds struct {
	name string
	// access, refresh and reference are one refreshable token; minted is a
	// token an administrator minted under another spelling of the name;
	// encrypted is the encrypted password.
	access, refresh, reference, minted, encrypted string
}

// newRevocation opens a world where the SAML model is the designated
// provider.
func newRevocation(t *testing.T, backend string, wrap func(harness.Store) harness.Store) *firstSignIn {
	t.Helper()
	return newFirstSignInWith(t, backend, firstOptions{setting: firstSAML, kinds: []string{firstSAML}, wrapStore: wrap})
}

// samlIn signs name in through the SAML model and returns the browser,
// which holds the session and a signed-in approval not yet approved.
func (w *firstSignIn) samlIn(name string) *ssoBrowser {
	w.t.Helper()
	if !w.signIn(firstSAML, name) {
		w.t.Fatalf("the SAML sign-in of %s was refused: %d %s", name, w.last.Code, w.last.Body)
	}
	return w.signedIn
}

// issue gives name one credential of every stored kind. An encrypted
// password stands for a password and authenticates only while its user has
// one, so an administrator gives the provisioned user a password, with
// internal passwords switched back on beside the SAML setting.
func (w *firstSignIn) issue(name string) revCreds {
	w.t.Helper()
	m := decodeObject(w.t, w.adminCall(http.MethodPost, "/access/api/v1/tokens",
		`{"username":"`+name+`","scope":"applied-permissions/user","refreshable":true,"include_reference_token":true,"expires_in":3600}`,
		http.StatusOK))
	c := revCreds{name: name}
	c.access, _ = m["access_token"].(string)
	c.refresh, _ = m["refresh_token"].(string)
	c.reference, _ = m["reference_token"].(string)
	// A subject keeps the spelling it was minted with, so the deletion
	// must find it by the folded name.
	c.minted = w.mint(strings.ToUpper(name))
	w.adminCall(http.MethodPut, internalSwitch, `{"enabled":true}`, http.StatusOK)
	w.adminCall(http.MethodPatch, "/access/api/v2/users/"+name,
		`{"password":"`+revPassword+`","internal_password_disabled":false}`, http.StatusOK)
	enc := do(w.t, w.h, http.MethodGet, encryptedPath, basic(name, revPassword), "")
	if enc.Code != http.StatusOK {
		w.t.Fatalf("the encrypted password of %s: %d %s", name, enc.Code, enc.Body)
	}
	c.encrypted = enc.Body.String()
	if c.access == "" || c.refresh == "" || c.reference == "" || c.encrypted == "" {
		w.t.Fatalf("credentials of %s: %+v", name, c)
	}
	return c
}

// answers is the status revProbe gives each of c's credentials.
func (w *firstSignIn) answers(c revCreds) map[string]int {
	w.t.Helper()
	out := map[string]int{}
	for kind, auth := range map[string]map[string]string{
		"access": bearerAuth(c.access), "reference": bearerAuth(c.reference), "minted": bearerAuth(c.minted),
		"encrypted password": basic(c.name, c.encrypted),
	} {
		out[kind] = do(w.t, w.h, http.MethodGet, revProbe, auth, "").Code
	}
	return out
}

// wantAll fails unless every credential of c answers want.
func (w *firstSignIn) wantAll(what string, c revCreds, want int) {
	w.t.Helper()
	for kind, code := range w.answers(c) {
		if code != want {
			w.t.Errorf("%s: the %s of %s answers %d, want %d", what, kind, c.name, code, want)
		}
	}
}

// refresh sends c's refresh grant and returns the status.
func (w *firstSignIn) refresh(c revCreds) int {
	w.t.Helper()
	grant := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {c.refresh}}.Encode()
	return do(w.t, w.h, http.MethodPost, "/access/api/v1/tokens", formAs(bearerAuth(c.access)), grant).Code
}

// tokenIDs is the ids of the stored tokens whose subject names name, in
// any letter case.
func (w *firstSignIn) tokenIDs(name string) []string {
	w.t.Helper()
	var ids []string
	page := kernel.Page{Limit: 500}
	for {
		toks, next, err := w.rt.Store.Tokens().List(w.t.Context(), accesstest.TokenFilter{}, page)
		if err != nil {
			w.t.Fatal(err)
		}
		for _, tok := range toks {
			if i := strings.LastIndex(tok.Subject, "/users/"); i >= 0 && strings.EqualFold(tok.Subject[i+len("/users/"):], name) {
				ids = append(ids, tok.ID)
			}
		}
		if next == "" {
			break
		}
		page.After = next
	}
	slices.Sort(ids)
	return ids
}

func (w *firstSignIn) setActive(name string, active bool) {
	w.t.Helper()
	body := scimDeactivate
	if active {
		body = scimActivate
	}
	got := scimOK(w.t, w.h, http.MethodPatch, scimUsers+"/"+name, w.scim, body, http.StatusOK)
	if got["active"] != active {
		w.t.Fatalf("PATCH active=%v answered %v", active, got)
	}
}

func (w *firstSignIn) scimDelete(name string) {
	w.t.Helper()
	scimOK(w.t, w.h, http.MethodDelete, scimUsers+"/"+name, w.scim, "", http.StatusNoContent)
}

// tab is a new npm login in a browser that holds of's SSO session cookie.
func (w *firstSignIn) tab(of *ssoBrowser) *ssoBrowser {
	return (&ssoWorld{t: w.t, h: w.h}).tab(of)
}

// signedInAs reports whether b's approval page, loaded with b's cookies,
// shows the approval signed in as name.
func signedInAs(b *ssoBrowser, name string) bool {
	b.t.Helper()
	page := b.do(http.MethodGet, b.page, "", nil)
	return page.Code == http.StatusOK && strings.Contains(page.Body.String(), "Signed in as "+name)
}

// approved is a new approval in of's session, approved and not redeemed.
func (w *firstSignIn) approved(of *ssoBrowser, name string) *ssoBrowser {
	w.t.Helper()
	tab := w.tab(of)
	if !signedInAs(tab, name) {
		w.t.Fatalf("the session of %s does not sign a new approval in", name)
	}
	if rec := tab.approve(); rec.Code != http.StatusOK {
		w.t.Fatal("consent", rec.Code, rec.Body)
	}
	return tab
}

// TestAccSCIMDeactivateDeletesTokens: a deactivation deletes every token
// record of the user in its transaction, a reactivation restores none, and a
// PATCH that is refused changes nothing (SR-41).
func TestAccSCIMDeactivateDeletesTokens(t *testing.T) {
	eachBackend(t, func(t *testing.T, backend string) {
		w := newRevocation(t, backend, nil)
		w.provision(revUser)
		w.provision(revOther)
		w.samlIn(revUser)
		w.samlIn(revOther)
		mine, other := w.issue(revUser), w.issue(revOther)
		otherIDs := w.tokenIDs(revOther)
		ok := t.Run("deactivate", func(t *testing.T) {
			w.t = t
			w.wantAll("before", mine, http.StatusOK)
			w.setActive(revUser, false)
			w.wantAll("after the deactivation", mine, http.StatusUnauthorized)
			if ids := w.tokenIDs(revUser); len(ids) != 0 {
				t.Errorf("token records of the deactivated user remain: %v", ids)
			}
			w.wantAll("another user", other, http.StatusOK)
			if ids := w.tokenIDs(revOther); !slices.Equal(ids, otherIDs) {
				t.Errorf("another user's token records changed: %v, were %v", ids, otherIDs)
			}
		})
		ok = ok && t.Run("reactivate", func(t *testing.T) {
			w.t = t
			w.setActive(revUser, true)
			if u := w.stored(revUser); u.Status != accesstest.UserEnabled {
				t.Fatalf("stored %s", u.Status)
			}
			w.wantAll("after the reactivation", mine, http.StatusUnauthorized)
			if code := w.refresh(mine); code == http.StatusOK {
				t.Errorf("the refresh grant of a token deleted by the deactivation answered %d", code)
			}
			if ids := w.tokenIDs(revUser); len(ids) != 0 {
				t.Errorf("token records came back: %v", ids)
			}
			// The grant is refused for the deactivation, not for its form.
			if code := w.refresh(other); code != http.StatusOK {
				t.Errorf("another user's refresh grant answered %d", code)
			}
		})
		if !ok {
			return
		}
		t.Run("atomic-patch", func(t *testing.T) {
			w.t = t
			b := w.samlIn(revUser)
			again := w.issue(revUser)
			ids := w.tokenIDs(revUser)
			rec := scimCall(t, w.h, http.MethodPatch, scimUsers+"/"+revUser, w.scim,
				scimPatch(`{"op":"replace","path":"active","value":false},{"op":"remove","path":"emails"}`))
			scimRefused(t, "a deactivation followed by an invalid operation", rec, http.StatusBadRequest, "mutability")
			if u := w.stored(revUser); u.Status != accesstest.UserEnabled {
				t.Errorf("the refused PATCH stored %s", u.Status)
			}
			w.wantAll("after the refused PATCH", again, http.StatusOK)
			if got := w.tokenIDs(revUser); !slices.Equal(got, ids) {
				t.Errorf("the refused PATCH changed the token records: %v, were %v", got, ids)
			}
			if !signedInAs(w.tab(b), revUser) {
				t.Error("the refused PATCH ended the session")
			}
		})
	})
}

// TestAccSCIMDeactivateRegistryToken: a Docker registry token is stored
// nowhere, so nothing deletes it; it is refused at its next use because its
// user is (SR-41).
func TestAccSCIMDeactivateRegistryToken(t *testing.T) {
	eachBackend(t, func(t *testing.T, backend string) {
		w := newRevocation(t, backend, nil)
		w.dockerRepo()
		w.provision(revUser)
		w.provision(revOther)
		mine, other := w.registryToken(w.mint(revUser)), w.registryToken(w.mint(revOther))
		for name, tok := range map[string]map[string]string{revUser: mine, revOther: other} {
			if rec := do(t, w.h, http.MethodGet, "/v2/", tok, ""); rec.Code != http.StatusOK {
				t.Fatalf("the registry token of %s before: %d %s", name, rec.Code, rec.Body)
			}
		}
		w.setActive(revUser, false)
		rec := do(t, w.h, http.MethodGet, "/v2/", mine, "")
		if rec.Code != http.StatusUnauthorized || !strings.HasPrefix(rec.Header().Get("WWW-Authenticate"), "Bearer realm=") {
			t.Errorf("the registry token after the deactivation: %d %v", rec.Code, rec.Header())
		}
		if rec := do(t, w.h, http.MethodGet, revDockerBlob, mine, ""); rec.Code != http.StatusUnauthorized {
			t.Errorf("a pull with the registry token after the deactivation: %d", rec.Code)
		}
		if rec := do(t, w.h, http.MethodGet, "/v2/", other, ""); rec.Code != http.StatusOK {
			t.Errorf("another user's registry token: %d", rec.Code)
		}
		// It was issued to the holder of a stored token, which the
		// deactivation deleted: enabling the user again does not revive it.
		w.setActive(revUser, true)
		if rec := do(t, w.h, http.MethodGet, "/v2/", mine, ""); rec.Code != http.StatusUnauthorized {
			t.Errorf("the registry token after the reactivation: %d, want 401: its parent token is deleted", rec.Code)
		}
	})
}

const (
	revDockerRepo = "docker-local"
	revLayer      = "registry layer"
)

// revDockerBlob is the path of the one blob dockerRepo pushes.
var revDockerBlob = "/v2/" + revDockerRepo + "/app/blobs/sha256:" + sha256Hex(revLayer)

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// dockerRepo creates a local Docker repository and pushes one blob to it as
// the administrator, as a client does: an upload session, then its digest.
func (w *firstSignIn) dockerRepo() {
	w.t.Helper()
	if err := w.rt.Store.Repos().Create(w.t.Context(), *repo.Defaults(&repo.Config{Key: revDockerRepo, Class: repo.Local, PackageType: repo.Docker})); err != nil {
		w.t.Fatal(err)
	}
	start := do(w.t, w.h, http.MethodPost, "/v2/"+revDockerRepo+"/app/blobs/uploads/", w.admin, "")
	if start.Code != http.StatusAccepted {
		w.t.Fatalf("upload session: %d %s", start.Code, start.Body)
	}
	loc, err := url.Parse(start.Header().Get("Location"))
	if err != nil {
		w.t.Fatal(err)
	}
	q := loc.Query()
	q.Set("digest", "sha256:"+sha256Hex(revLayer))
	loc.RawQuery = q.Encode()
	headers := map[string]string{"Content-Type": "application/octet-stream"}
	maps.Copy(headers, w.admin)
	if rec := do(w.t, w.h, http.MethodPut, loc.RequestURI(), headers, revLayer); rec.Code != http.StatusCreated {
		w.t.Fatalf("blob push: %d %s", rec.Code, rec.Body)
	}
}

// registryToken is the registry token the holder of token obtains to pull
// the image dockerRepo pushed, as a Bearer credential.
func (w *firstSignIn) registryToken(token string) map[string]string {
	w.t.Helper()
	rec := do(w.t, w.h, http.MethodGet, "/v2/token?scope=repository:"+revDockerRepo+"/app:pull", bearerAuth(token), "")
	body := decodeObject(w.t, rec.Body.String())
	raw, _ := body["token"].(string)
	if rec.Code != http.StatusOK || raw == "" {
		w.t.Fatalf("registry token: %d %s", rec.Code, rec.Body)
	}
	return bearerAuth(raw)
}

// TestAccSCIMDeleteDeletesTokens: a SCIM DELETE deletes the user's tokens,
// and a user created again under the name gets none of them back (SR-41).
func TestAccSCIMDeleteDeletesTokens(t *testing.T) {
	eachBackend(t, func(t *testing.T, backend string) {
		w := newRevocation(t, backend, nil)
		w.provision(revUser)
		w.provision(revOther)
		w.samlIn(revUser)
		w.samlIn(revOther)
		mine, other := w.issue(revUser), w.issue(revOther)
		w.wantAll("before", mine, http.StatusOK)
		w.scimDelete(revUser)
		w.wantAll("after the delete", mine, http.StatusUnauthorized)
		if ids := w.tokenIDs(revUser); len(ids) != 0 {
			t.Errorf("token records of the deleted user remain: %v", ids)
		}
		w.provision(revUser)
		w.wantAll("after the name was created again", mine, http.StatusUnauthorized)
		if code := w.refresh(mine); code == http.StatusOK {
			t.Errorf("the refresh grant of the deleted user's token answered %d", code)
		}
		w.wantAll("another user", other, http.StatusOK)
		if code := w.refresh(other); code != http.StatusOK {
			t.Errorf("another user's refresh grant answered %d", code)
		}
	})
}

// revHeld is what one user holds in the browser: the approval its sign-in
// opened, signed in and not yet approved, and one approved and not yet
// redeemed. session is the browser whose cookie is the SSO session's, nil
// for a password sign-in.
type revHeld struct {
	pending, approved, session *ssoBrowser
}

// holdSSO signs name in through the SAML model and opens the approvals.
func (w *firstSignIn) holdSSO(name string) revHeld {
	w.t.Helper()
	b := w.samlIn(name)
	return revHeld{pending: b, approved: w.approved(b, name), session: b}
}

// passwordIn signs name in on a new approval with the password form.
func (w *firstSignIn) passwordIn(name string) (*ssoBrowser, bool) {
	w.t.Helper()
	b := w.browser()
	b.open()
	b.post(b.page, url.Values{"action": {"login"}, "username": {name}, "password": {revPassword}})
	return b, signedInAs(b, name)
}

// holdPassword signs name in with the password form on two approvals and
// approves the second.
func (w *firstSignIn) holdPassword(name string) revHeld {
	w.t.Helper()
	var h revHeld
	for _, b := range []**ssoBrowser{&h.pending, &h.approved} {
		var ok bool
		if *b, ok = w.passwordIn(name); !ok {
			w.t.Fatalf("the password sign-in of %s was refused", name)
		}
	}
	if rec := h.approved.approve(); rec.Code != http.StatusOK {
		w.t.Fatal("consent", rec.Code, rec.Body)
	}
	return h
}

// gone fails unless nothing h holds is left: the pending approval's page
// asks for sign-in, the approved approval redeems nothing, and the session
// cookie signs no new approval in.
func (w *firstSignIn) gone(what, name string, h revHeld) {
	w.t.Helper()
	before := len(w.tokenIDs(name))
	if signedInAs(h.pending, name) {
		w.t.Errorf("%s: the pending approval is still signed in", what)
	}
	if code, raw := h.approved.redeem(); code != http.StatusBadRequest || raw != "" {
		w.t.Errorf("%s: the approved approval polls %d, token issued %v; want the login error", what, code, raw != "")
	}
	if h.session != nil && signedInAs(w.tab(h.session), name) {
		w.t.Errorf("%s: the session still signs a new approval in", what)
	}
	if after := len(w.tokenIDs(name)); after != before {
		w.t.Errorf("%s: %d tokens were issued", what, after-before)
	}
}

// kept fails unless everything h holds still works.
func (w *firstSignIn) kept(what, name string, h revHeld) {
	w.t.Helper()
	if !signedInAs(h.pending, name) {
		w.t.Errorf("%s: the pending approval of %s is signed out", what, name)
	}
	if h.session != nil && !signedInAs(w.tab(h.session), name) {
		w.t.Errorf("%s: the session of %s is ended", what, name)
	}
	if code, raw := h.approved.redeem(); code != http.StatusOK || raw == "" {
		w.t.Errorf("%s: the approved approval of %s polls %d", what, name, code)
	}
}

// revRemoval is one way a user's access ends, and the way the name becomes
// usable again. Sessions are probed only after restore: while the user is
// refused, a session is refused at its next use whether or not it was
// ended, so only a user that is enabled again tells an ended session from
// one that is merely refused.
type revRemoval struct {
	// noAutoCreate is the SAML setting's auto-creation switch, off where a
	// sign-in would otherwise create the deleted name again.
	noAutoCreate bool
	remove       func(w *firstSignIn, name string)
	// refusedSAML fails unless a new sign-in through the SAML model signs
	// the removed name in to nothing.
	refusedSAML func(w *firstSignIn, name string)
	// restore makes name an enabled user again; password says whether it
	// signs in with revPassword.
	restore func(w *firstSignIn, name string, password bool)
}

func (w *firstSignIn) passwordUser(name string) {
	w.t.Helper()
	w.adminCall(http.MethodPost, "/access/api/v2/users",
		`{"username":"`+name+`","email":"`+name+`@example.com","password":"`+revPassword+`"}`, http.StatusCreated)
}

func revDeactivation() revRemoval {
	return revRemoval{
		remove: func(w *firstSignIn, name string) { w.setActive(name, false) },
		refusedSAML: func(w *firstSignIn, name string) {
			w.t.Helper()
			if w.signIn(firstSAML, name) {
				w.t.Fatal("a deactivated user signed in through the SAML model")
			}
		},
		restore: func(w *firstSignIn, name string, _ bool) { w.setActive(name, true) },
	}
}

func revDeletion() revRemoval {
	return revRemoval{
		noAutoCreate: true,
		remove:       func(w *firstSignIn, name string) { w.scimDelete(name) },
		// The provider still knows the name, which is no user here any
		// more: the sign-in is a transient one, offered no approval.
		refusedSAML: func(w *firstSignIn, name string) {
			w.t.Helper()
			b := w.browser()
			a := w.samlChoose(b, "corp", accesstest.SAMLIdentity{NameID: name, Format: w.samlFormat})
			if rec := w.acs(b, "corp", a); rec.Code != http.StatusSeeOther {
				w.t.Fatal("ACS", rec.Code, rec.Body)
			}
			if page := b.finish(); page.Code != http.StatusBadRequest || strings.Contains(page.Body.String(), "Approve") {
				w.t.Fatal("a deleted user was offered approval", page.Code, page.Body)
			}
			w.noUser(name)
		},
		restore: func(w *firstSignIn, name string, password bool) {
			if password {
				w.passwordUser(name)
				return
			}
			w.provision(name)
		},
	}
}

// endsSessions is TestAccSCIMDeactivateEndsSessions and
// TestAccSCIMDeleteEndsSessions: once the write commits, with no request by
// the user, its sessions and approvals are gone, and another user's are
// untouched (SR-42).
func endsSessions(t *testing.T, r revRemoval) {
	eachBackend(t, func(t *testing.T, backend string) {
		t.Run("sso", func(t *testing.T) {
			w := newFirstSignInWith(t, backend, firstOptions{setting: firstSAML, kinds: []string{firstSAML}, noAutoCreate: r.noAutoCreate})
			w.provision(revUser)
			w.provision(revOther)
			mine, other := w.holdSSO(revUser), w.holdSSO(revOther)
			r.remove(w, revUser)
			r.refusedSAML(w, revUser)
			r.restore(w, revUser, false)
			w.gone("after the removal", revUser, mine)
			w.kept("another user", revOther, other)

			// And while the user is still refused, with nothing restored.
			again := w.holdSSO(revUser)
			r.remove(w, revUser)
			w.gone("while the user is refused", revUser, again)
		})
		t.Run("password", func(t *testing.T) {
			w := newFirstSignInWith(t, backend, firstOptions{})
			// A wrong password is not what these refusals are.
			w.adminCall(http.MethodPut, secLockPol, `{"enabled":false,"loginAttempts":2}`, http.StatusOK)
			w.passwordUser(revUser)
			w.passwordUser(revOther)
			mine, other := w.holdPassword(revUser), w.holdPassword(revOther)
			r.remove(w, revUser)
			if _, ok := w.passwordIn(revUser); ok {
				t.Fatal("a removed user signed in with the password form")
			}
			r.restore(w, revUser, true)
			w.gone("after the removal", revUser, mine)
			w.kept("another user", revOther, other)

			again := w.holdPassword(revUser)
			r.remove(w, revUser)
			w.gone("while the user is refused", revUser, again)
		})
	})
}

func TestAccSCIMDeactivateEndsSessions(t *testing.T) { endsSessions(t, revDeactivation()) }

func TestAccSCIMDeleteEndsSessions(t *testing.T) { endsSessions(t, revDeletion()) }

// revFault fails one store call of a write while op names it.
type revFault struct{ op string }

type revFaultStore struct {
	harness.Store
	f *revFault
}

func (s revFaultStore) Tokens() accesstest.TokenStore { return revFaultTokens{s.Store.Tokens(), s.f} }
func (s revFaultStore) Users() accesstest.UserStore   { return revFaultUsers{s.Store.Users(), s.f} }

type revFaultTokens struct {
	accesstest.TokenStore
	f *revFault
}

func (s revFaultTokens) Delete(ctx context.Context, id string) error {
	if s.f.op == "tokens.delete" {
		return errBoom
	}
	return s.TokenStore.Delete(ctx, id) //nolint:wrapcheck // test double
}

type revFaultUsers struct {
	accesstest.UserStore
	f *revFault
}

func (s revFaultUsers) Update(ctx context.Context, u accesstest.User) error {
	if s.f.op == "users.update" {
		return errBoom
	}
	return s.UserStore.Update(ctx, u) //nolint:wrapcheck // test double
}

// TestAccSCIMDeactivateRollsBackWhole: a deactivation that fails changes
// nothing. With the token deletion failing no token is deleted; with the
// user's own write failing, after its tokens were deleted and its sessions
// queued to end, the tokens are back and no session ended (SR-41, SR-42).
func TestAccSCIMDeactivateRollsBackWhole(t *testing.T) {
	eachBackend(t, func(t *testing.T, backend string) {
		for _, op := range []string{"tokens.delete", "users.update"} {
			t.Run(op, func(t *testing.T) {
				f := &revFault{}
				w := newRevocation(t, backend, func(st harness.Store) harness.Store { return revFaultStore{Store: st, f: f} })
				w.provision(revUser)
				h := w.holdSSO(revUser)
				c := w.issue(revUser)
				ids := w.tokenIDs(revUser)

				f.op = op
				rec := scimCall(t, w.h, http.MethodPatch, scimUsers+"/"+revUser, w.scim, scimDeactivate)
				f.op = ""
				scimRefused(t, "a deactivation whose "+op+" fails", rec, http.StatusInternalServerError, "")

				if u := w.stored(revUser); u.Status != accesstest.UserEnabled {
					t.Errorf("the failed deactivation stored %s", u.Status)
				}
				w.wantAll("after the failed deactivation", c, http.StatusOK)
				if got := w.tokenIDs(revUser); !slices.Equal(got, ids) {
					t.Errorf("the failed deactivation changed the token records: %v, were %v", got, ids)
				}
				w.kept("after the failed deactivation", revUser, h)

				// The same request succeeds once the store does.
				w.setActive(revUser, false)
				w.wantAll("after the deactivation", c, http.StatusUnauthorized)
			})
		}
	})
}

// TestAccSCIMMembershipRemovalIsImmediate: a membership removal deletes no
// token and ends no session; the access the group gave stops at the user's
// next request, for a plain token and a registry token, and is back once
// the user is (SR-43, P22 owner decision 45). A token scoped to the group
// is a grant of the group itself (decision 0006, "Token scopes"): it reads
// on after the removal, and stops only when it is revoked or its user is
// deactivated.
func TestAccSCIMMembershipRemovalIsImmediate(t *testing.T) {
	const group = "rev-group"
	eachBackend(t, func(t *testing.T, backend string) {
		w := newRevocation(t, backend, nil)
		w.dockerRepo()
		w.provision(revUser)
		w.provision(revOther)
		w.scimPost(scimGroups, scimGroupBody(group, revUser))
		w.grantOnly(group, "libs-local", revDockerRepo)
		// The approval page needs its user to see npm-login, which is not
		// what the group grants here: the session must outlive the removal.
		w.grantOnly("readers", "npm-login")

		b := w.samlIn(revUser)
		plain := bearerAuth(w.mint(revUser))
		groupToken := func() string {
			t.Helper()
			minted := decodeObject(t, w.adminCall(http.MethodPost, "/access/api/v1/tokens",
				`{"username":"`+revUser+`","scope":"applied-permissions/groups:`+group+`","expires_in":3600,"force_revocable":true}`, http.StatusOK))
			raw, _ := minted["access_token"].(string)
			if raw == "" {
				t.Fatalf("no groups-scoped token: %v", minted)
			}
			return raw
		}
		scoped, revoked := bearerAuth(groupToken()), groupToken()
		registry := w.registryToken(w.mint(revUser))
		ids := w.tokenIDs(revUser)
		// What a caller who never held the group gets.
		never := do(t, w.h, http.MethodGet, linkFile, bearerAuth(w.mint(revOther)), "").Code
		if never == http.StatusOK || never == http.StatusUnauthorized {
			t.Fatalf("a read without the group answered %d", never)
		}

		// file is what the plain token's read answers; the groups-scoped
		// one answers scopedFile. The registry token pulls a blob, which
		// is unknown (404 BLOB_UNKNOWN) without the right, and a tag the
		// image does not have, which tells the two apart: 404 for a caller
		// who may read there and 403 for one who may not.
		reads := func(what string, file, scopedFile, blob, tag int) {
			t.Helper()
			if rec := do(t, w.h, http.MethodGet, linkFile, plain, ""); rec.Code != file {
				t.Errorf("%s: a read with the plain token answered %d, want %d", what, rec.Code, file)
			}
			if rec := do(t, w.h, http.MethodGet, linkFile, scoped, ""); rec.Code != scopedFile {
				t.Errorf("%s: a read with the groups-scoped token answered %d, want %d", what, rec.Code, scopedFile)
			}
			if rec := do(t, w.h, http.MethodGet, revDockerBlob, registry, ""); rec.Code != blob {
				t.Errorf("%s: a pull with the registry token answered %d, want %d: %s", what, rec.Code, blob, rec.Body)
			} else if blob == http.StatusNotFound && !strings.Contains(rec.Body.String(), `"BLOB_UNKNOWN"`) {
				t.Errorf("%s: a pull with the registry token answered %s", what, rec.Body)
			}
			if rec := do(t, w.h, http.MethodGet, "/v2/"+revDockerRepo+"/app/manifests/absent", registry, ""); rec.Code != tag {
				t.Errorf("%s: a tag read with the registry token answered %d, want %d: %s", what, rec.Code, tag, rec.Body)
			}
		}
		reads("with the group", http.StatusOK, http.StatusOK, http.StatusOK, http.StatusNotFound)

		scimOK(t, w.h, http.MethodPut, scimGroupPath(group), w.scim, scimGroupBody(group), http.StatusOK)
		// The authorization refusal, never 401: the tokens are untouched.
		reads("after the removal", never, http.StatusOK, http.StatusNotFound, http.StatusForbidden)
		if got := w.tokenIDs(revUser); !slices.Equal(got, ids) {
			t.Errorf("the removal changed the token records: %v, were %v", got, ids)
		}
		// Revoking a groups-scoped token is what cuts it off.
		if rec := do(t, w.h, http.MethodGet, linkFile, bearerAuth(revoked), ""); rec.Code != http.StatusOK {
			t.Errorf("the second groups-scoped token before its revocation: %d", rec.Code)
		}
		if err := w.rt.Tokens.RevokeValue(t.Context(), revoked); err != nil {
			t.Fatal(err)
		}
		if rec := do(t, w.h, http.MethodGet, linkFile, bearerAuth(revoked), ""); rec.Code != http.StatusUnauthorized {
			t.Errorf("a revoked groups-scoped token answered %d", rec.Code)
		}
		if rec := do(t, w.h, http.MethodGet, revProbe, plain, ""); rec.Code != http.StatusOK {
			t.Errorf("the plain token no longer authenticates: %d", rec.Code)
		}
		if rec := do(t, w.h, http.MethodGet, "/v2/", registry, ""); rec.Code != http.StatusOK {
			t.Errorf("the registry token no longer authenticates: %d", rec.Code)
		}
		if !signedInAs(w.tab(b), revUser) {
			t.Error("the removal ended the session")
		}

		scimOK(t, w.h, http.MethodPut, scimGroupPath(group), w.scim, scimGroupBody(group, revUser), http.StatusOK)
		reads("after the user was added back", http.StatusOK, http.StatusOK, http.StatusOK, http.StatusNotFound)

		// Deactivating the user is the other thing that cuts the
		// groups-scoped token off, member or not.
		scimOK(t, w.h, http.MethodPut, scimGroupPath(group), w.scim, scimGroupBody(group), http.StatusOK)
		reads("after the second removal", never, http.StatusOK, http.StatusNotFound, http.StatusForbidden)
		w.setActive(revUser, false)
		reads("after the deactivation", http.StatusUnauthorized, http.StatusUnauthorized, http.StatusUnauthorized,
			http.StatusUnauthorized)
	})
}

// TestAccSCIMInFlightRequestCompletes: a request authorised before the
// deactivation committed completes, and the next one with the same token
// answers 401 (SR-44, the stated exception to SR-40's bound).
func TestAccSCIMInFlightRequestCompletes(t *testing.T) {
	// Far more than the socket buffers of a loopback connection hold, so
	// the handler is still writing when the deactivation commits.
	const size = 48 << 20
	eachBackend(t, func(t *testing.T, backend string) {
		w := newRevocation(t, backend, nil)
		w.provision(revUser)
		token := w.mint(revUser)
		body := strings.Repeat("0123456789abcdef", size/16)
		const path = "/artifactory/libs-local/big/artifact.bin"
		headers := map[string]string{"Content-Type": "application/octet-stream"}
		maps.Copy(headers, w.admin)
		if rec := do(t, w.h, http.MethodPut, path, headers, body); rec.Code != http.StatusCreated {
			t.Fatalf("deploy: %d %s", rec.Code, rec.Body)
		}
		srv := httptest.NewServer(w.h)
		defer srv.Close()
		get := func() *http.Response {
			t.Helper()
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+path, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+token)
			resp, err := srv.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			return resp
		}
		resp := get()
		defer resp.Body.Close() //nolint:errcheck // a test's read side
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("download: %d", resp.StatusCode)
		}
		sum := sha256.New()
		if _, err := io.CopyN(sum, resp.Body, 64<<10); err != nil {
			t.Fatal(err)
		}
		w.setActive(revUser, false)
		n, err := io.Copy(sum, resp.Body)
		if err != nil || n+64<<10 != size {
			t.Fatalf("the download in flight read %d more bytes: %v", n, err)
		}
		if want := sha256.Sum256([]byte(body)); !slices.Equal(sum.Sum(nil), want[:]) {
			t.Fatal("the download in flight delivered other bytes")
		}
		next := get()
		defer next.Body.Close() //nolint:errcheck // a test's read side
		if next.StatusCode != http.StatusUnauthorized {
			t.Fatalf("the next request with the same token answered %d", next.StatusCode)
		}
	})
}
