package access_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/pkg/containertest"
)

// How a user SCIM created is linked to external sign-ins (research 45,
// "Linking provisioned users", SR-35 to SR-39). Every test runs the runtime
// as serve opens it, on SQLite and on PostgreSQL, creates its provisioned
// users and groups through the SCIM routes, and names the provider it signs
// in through in scim.sign_in_provider: the gate itself is
// scim_first_signin_test.go's.

const (
	linkUser    = "link-user"
	linkReaders = "link-readers"
	// linkFile is readable only through linkReaders once grantLinkReaders
	// has run.
	linkFile = "/artifactory/libs-local/ops/read.txt"
	// scimSentPassword is the password scimUserBody carries, as a
	// provisioning client's body does.
	scimSentPassword = "Sent-By-The-IdP-1"
	samlPersistent   = "urn:oasis:names:tc:SAML:2.0:nameid-format:persistent"
)

// linkKinds are the four provider kinds a provisioned user is linked by.
var linkKinds = map[string]string{"saml": firstSAML, "oauth": firstOAuth, "crowd": firstCrowd, "httpsso": firstHTTPSSO}

// scimPost creates a user or a group through SCIM and fails unless it
// answers 201.
func (w *firstSignIn) scimPost(path, body string) {
	w.t.Helper()
	scimOK(w.t, w.h, http.MethodPost, path, w.scim, body, http.StatusCreated)
}

// grantLinkReaders leaves linkReaders as the only grant of read on the two
// repositories.
func (w *firstSignIn) grantLinkReaders() {
	w.t.Helper()
	w.grantOnly(linkReaders, "libs-local", "npm-login")
}

// grantOnly leaves group as the only grant of read on repos: the seeded
// Anything permission, which gives every user's auto-join group read on
// every repository, is removed first, so a read that succeeds proves the
// membership SCIM wrote.
func (w *firstSignIn) grantOnly(group string, repos ...string) {
	w.t.Helper()
	ctx := w.t.Context()
	if err := w.rt.Store.Permissions().Delete(ctx, "Anything"); err != nil && !errors.Is(err, kernel.ErrNotFound) {
		w.t.Fatal(err)
	}
	// npm-login is among a caller's repos when the user approves in a
	// browser: an approval is refused to a user who cannot see the
	// repository it logs in to.
	targets := map[string]accesstest.Target{}
	for _, key := range repos {
		targets[key] = accesstest.Target{Include: []string{"**"}}
	}
	if err := w.rt.Store.Permissions().Create(ctx, accesstest.Permission{
		Name: group + "-read",
		Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
			Actions: accesstest.Grants{Groups: map[string]api.Actions{group: api.ActionRead}},
			Targets: targets,
		}},
	}); err != nil {
		w.t.Fatal(err)
	}
}

// mint returns a token an administrator mints for name.
func (w *firstSignIn) mint(name string) string {
	w.t.Helper()
	minted := decodeObject(w.t, w.adminCall(http.MethodPost, "/access/api/v1/tokens",
		`{"username":"`+name+`","scope":"applied-permissions/user","expires_in":3600}`, http.StatusOK))
	secret, _ := minted["access_token"].(string)
	if secret == "" {
		w.t.Fatalf("no token for %s: %v", name, minted)
	}
	return secret
}

// readAs reads linkFile with what the last accepted sign-in through value
// gave name: the token of the approval a browser sign-in signed in to, the
// Crowd password, or the proxy's header.
func (w *firstSignIn) readAs(value, name string) int {
	w.t.Helper()
	switch value {
	case firstSAML, firstOAuth:
		return do(w.t, w.h, http.MethodGet, linkFile, bearerAuth(approveAndRedeem(w.t, w.signedIn)), "").Code
	case firstCrowd:
		return do(w.t, w.h, http.MethodGet, linkFile, basic(name, firstCrowdPassword), "").Code
	case firstHTTPSSO:
		return w.proxied(name, linkFile).Code
	}
	w.t.Fatalf("no read through %q", value)
	return 0
}

// linked fails unless name is still the user SCIM created: in the internal
// realm, with no password and internal passwords off, and no administrator.
func (w *firstSignIn) linked(what, name string) accesstest.User {
	w.t.Helper()
	u := w.stored(name)
	if u.Realm != "internal" || len(u.PasswordHash) != 0 || !u.InternalPasswordDisabled || u.Admin {
		w.t.Fatalf("%s: the provisioned user is stored %+v", what, u)
	}
	return u
}

// TestAccSCIMLinkedSignIn: a user SCIM created, in a group SCIM gave it,
// signs in through each provider kind as that stored user, with the
// provider's auto-creation switch off and on, and reads what only the group
// grants. It stays an internal user with no password (SR-35 to SR-37).
func TestAccSCIMLinkedSignIn(t *testing.T) {
	eachBackend(t, func(t *testing.T, backend string) {
		for kind, value := range linkKinds {
			t.Run(kind, func(t *testing.T) {
				for name, off := range map[string]bool{"creation-on": false, "creation-off": true} {
					t.Run(name, func(t *testing.T) {
						w := newFirstSignInWith(t, backend, firstOptions{setting: value, kinds: []string{value}, noAutoCreate: off})
						if w.crowd != nil {
							w.crowd.AddUser(linkUser, firstCrowdPassword, firstAssertedEmail, true)
						}
						w.provision(linkUser)
						w.scimPost(scimGroups, scimGroupBody(linkReaders))
						w.grantLinkReaders()
						// Without the group the user reads nothing.
						token := bearerAuth(w.mint(linkUser))
						if rec := do(t, w.h, http.MethodGet, linkFile, token, ""); rec.Code == http.StatusOK || rec.Code == http.StatusUnauthorized {
							t.Fatalf("a read without the group answered %d", rec.Code)
						}
						scimOK(t, w.h, http.MethodPut, scimGroupPath(linkReaders), w.scim, scimGroupBody(linkReaders, linkUser), http.StatusOK)
						if rec := do(t, w.h, http.MethodGet, linkFile, token, ""); rec.Code != http.StatusOK {
							t.Fatalf("a read with the group SCIM gave answered %d", rec.Code)
						}

						if !w.signIn(value, linkUser) {
							t.Fatalf("%s refused the provisioned user: %d %s", value, w.last.Code, w.last.Body)
						}
						if code := w.readAs(value, linkUser); code != http.StatusOK {
							t.Fatalf("the read after the sign-in through %s answered %d", value, code)
						}
						u := w.linked("after the sign-in", linkUser)
						if u.LastLoggedIn.IsZero() || u.SignInPending || !slices.Contains(u.Groups, linkReaders) {
							t.Fatalf("after the sign-in: %+v", u)
						}
						switch value {
						case firstSAML:
							// The subject key qualifies the NameID with its
							// format, issuer and audience.
							if s := w.subject(value, linkUser); !strings.Contains(s, linkUser) || !strings.Contains(s, string(w.samlFormat)) {
								t.Fatalf("the SAML subject is %q", s)
							}
						case firstOAuth:
							if s := w.subject(value, linkUser); s != "915133742" {
								t.Fatalf("the OAuth subject is %q", s)
							}
						}
						// No other user was stored for the sign-in.
						users, _, err := w.rt.Store.Users().List(t.Context(), kernel.Page{Limit: 100})
						if err != nil {
							t.Fatal(err)
						}
						var names []string
						for _, x := range users {
							names = append(names, x.Name)
						}
						slices.Sort(names)
						if !slices.Equal(names, []string{"admin", "anonymous", linkUser, "provisioner"}) {
							t.Fatalf("stored users after the sign-in: %v", names)
						}
					})
				}
			})
		}
	})
}

// TestAccSCIMLinkedSubjectIsBound: the first SAML sign-in binds the
// provider's subject; a later one under the same name with another subject
// is refused and publishes nothing (research 44, XR-03).
func TestAccSCIMLinkedSubjectIsBound(t *testing.T) {
	eachBackend(t, func(t *testing.T, backend string) {
		w := newFirstSignIn(t, backend, firstSAML, nil, firstSAML)
		w.provision(linkUser)
		if !w.signIn(firstSAML, linkUser) {
			t.Fatal("the designated provider refused the provisioned user")
		}
		before, bound := w.stored(linkUser), w.subject(firstSAML, linkUser)
		if bound == "" {
			t.Fatal("the first sign-in bound no subject")
		}
		// The same NameID value in another format is another subject.
		w.samlFormat, w.email = samlPersistent, "other-subject@idp.example"
		if w.signIn(firstSAML, linkUser) {
			t.Fatal("a sign-in under the same name with another subject was accepted")
		}
		if w.signedIn.complete != "" {
			t.Fatalf("the refused sign-in was sent on to %s", w.signedIn.complete)
		}
		if after := w.stored(linkUser); !reflect.DeepEqual(after, before) || w.subject(firstSAML, linkUser) != bound {
			t.Fatalf("the refused sign-in published: %+v, subject %q", after, w.subject(firstSAML, linkUser))
		}
		// The bound subject still signs in.
		w.samlFormat = "urn:oasis:names:tc:SAML:1.1:nameid-format:unspecified"
		if !w.signIn(firstSAML, linkUser) {
			t.Fatal("the bound subject was refused afterwards")
		}
	})
}

// TestAccSCIMLinkedDisabledUserRefused: a user SCIM deactivated is refused
// by every provider kind after the provider answered, and nothing is
// recorded, whether or not the user had signed in before (XR-07).
func TestAccSCIMLinkedDisabledUserRefused(t *testing.T) {
	eachBackend(t, func(t *testing.T, backend string) {
		kinds := []string{firstSAML, firstOAuth, firstCrowd, firstHTTPSSO}
		w := newFirstSignIn(t, backend, firstSAML, nil, kinds...)
		for _, name := range []string{linkUser, "never-signed-in"} {
			w.crowd.AddUser(name, firstCrowdPassword, firstAssertedEmail, true)
			w.provision(name)
		}
		// linkUser signs in through every kind first, so each provider has
		// linked it and would sign it in again.
		for _, value := range kinds {
			if !w.signIn(value, linkUser) {
				t.Fatalf("%s refused the enabled user: %d %s", value, w.last.Code, w.last.Body)
			}
		}
		before := map[string]accesstest.User{}
		for _, name := range []string{linkUser, "never-signed-in"} {
			scimOK(t, w.h, http.MethodPatch, scimUsers+"/"+name, w.scim, scimDeactivate, http.StatusOK)
			before[name] = w.stored(name)
			if before[name].Status != accesstest.UserDisabled {
				t.Fatalf("%s was not disabled: %+v", name, before[name])
			}
		}
		for _, value := range kinds {
			for name, was := range before {
				asked := w.crowd.Calls("authentication")
				if w.signIn(value, name) {
					t.Fatalf("%s signed the disabled user %s in", value, name)
				}
				// A browser or proxied sign-in reaches the account's status
				// only once the provider has answered. A password is
				// refused for a disabled stored user before any directory
				// or Crowd is asked (authn.Authenticator.Basic), so no
				// password leaves the server for an account that cannot
				// sign in.
				if value == firstCrowd && w.crowd.Calls("authentication") != asked {
					t.Fatalf("Crowd was asked for the disabled user %s", name)
				}
				if after := w.stored(name); !reflect.DeepEqual(after, was) {
					t.Fatalf("the refusal of %s through %s recorded something: %+v, was %+v", name, value, after, was)
				}
			}
		}
		if w.subject(firstSAML, "never-signed-in") != "" || w.subject(firstOAuth, "never-signed-in") != "" {
			t.Fatal("a refused sign-in bound a subject")
		}
		// The refusals were the account's: not one was the first-sign-in gate.
		for _, line := range w.refusals(0) {
			if line.User == linkUser {
				t.Fatalf("a disabled, signed-in user was refused as pending: %+v", line)
			}
		}
	})
}

// TestAccSCIMLinkedEmail: a SAML sign-in asserting another email changes a
// provisioned user's stored email; an OAuth sign-in asserting another one
// does not (XR-05).
func TestAccSCIMLinkedEmail(t *testing.T) {
	eachBackend(t, func(t *testing.T, backend string) {
		w := newFirstSignIn(t, backend, firstSAML, nil, firstSAML, firstOAuth)
		if u := w.provision(linkUser); u.Email != linkUser+"@scim.example" {
			t.Fatalf("SCIM stored the email %q", u.Email)
		}
		w.email = "from-saml@idp.example"
		if !w.signIn(firstSAML, linkUser) {
			t.Fatal("the designated provider refused the provisioned user")
		}
		if got := w.linked("after SAML", linkUser).Email; got != "from-saml@idp.example" {
			t.Fatalf("after the SAML sign-in the email is %q", got)
		}
		w.email = "from-oauth@idp.example"
		if !w.signIn(firstOAuth, linkUser) {
			t.Fatal("OAuth refused a user who has signed in")
		}
		if got := w.linked("after OAuth", linkUser).Email; got != "from-saml@idp.example" {
			t.Fatalf("after the OAuth sign-in the email is %q", got)
		}
		// The last writer wins: SCIM sets it again.
		scimOK(t, w.h, http.MethodPut, scimUsers+"/"+linkUser, w.scim, scimUserBody(linkUser, "from-scim@scim.example"), http.StatusOK)
		if got := w.linked("after SCIM", linkUser).Email; got != "from-scim@scim.example" {
			t.Fatalf("after the SCIM PUT the email is %q", got)
		}
	})
}

// TestAccSCIMNoPassword: a password in a SCIM POST, PUT or PATCH is never
// stored, returned or logged, and does not authenticate (SR-36).
func TestAccSCIMNoPassword(t *testing.T) {
	eachBackend(t, func(t *testing.T, backend string) {
		// No provider is enabled, so internal passwords are on and a 401
		// is the missing password's, not a switch's.
		w := newFirstSignIn(t, backend, "", nil)
		// Eight wrong passwords follow; locked or suspended, the name
		// would answer 403 whatever the password, which would prove
		// nothing about it.
		w.adminCall(http.MethodPut, secLockPol, `{"enabled":false,"loginAttempts":2}`, http.StatusOK)
		w.adminCall(http.MethodPut, accessLockPath, `{"clientLoginSuspensionEnabled":false}`, http.StatusOK)
		passwords := map[string]string{"POST": scimSentPassword, "PUT": "Sent-In-A-Put-2", "PATCH": "Sent-In-A-Patch-3", "pathless PATCH": "Sent-Pathless-4"}
		answers := map[string]string{
			"POST": scimCall(t, w.h, http.MethodPost, scimUsers, w.scim, scimUserBody(linkUser, "link@scim.example")).Body.String(),
			"PUT": scimCall(t, w.h, http.MethodPut, scimUsers+"/"+linkUser, w.scim,
				strings.Replace(scimUserBody(linkUser, "put@scim.example"), scimSentPassword, passwords["PUT"], 1)).Body.String(),
			"PATCH": scimCall(t, w.h, http.MethodPatch, scimUsers+"/"+linkUser, w.scim,
				scimPatch(`{"op":"replace","path":"password","value":"`+passwords["PATCH"]+`"}`)).Body.String(),
			"pathless PATCH": scimCall(t, w.h, http.MethodPatch, scimUsers+"/"+linkUser, w.scim,
				scimPatch(`{"op":"replace","value":{"password":"`+passwords["pathless PATCH"]+`","active":true}}`)).Body.String(),
		}
		u := w.stored(linkUser)
		if len(u.PasswordHash) != 0 || !u.InternalPasswordDisabled || u.Email != "put@scim.example" {
			t.Fatalf("after the three writes: %+v", u)
		}
		for write, password := range passwords {
			if !strings.Contains(answers[write], `"userName":"`+linkUser+`"`) {
				t.Fatalf("the %s did not answer the user: %s", write, answers[write])
			}
			for where, text := range map[string]string{"the " + write + " answer": answers[write], "the server log": w.log.String()} {
				if strings.Contains(text, password) {
					t.Errorf("%s holds the password of the %s", where, write)
				}
			}
			if rec := do(t, w.h, http.MethodGet, "/artifactory/api/repositories", basic(linkUser, password), ""); rec.Code != http.StatusUnauthorized {
				t.Errorf("Basic with the password of the %s: %d", write, rec.Code)
			}
			if rec := do(t, w.h, http.MethodGet, "/artifactory/api/security/encryptedPassword", basic(linkUser, password), ""); rec.Code != http.StatusUnauthorized {
				t.Errorf("encryptedPassword with the password of the %s: %d", write, rec.Code)
			}
		}
		if got := w.stored(linkUser); len(got.PasswordHash) != 0 {
			t.Fatalf("a sign-in attempt stored a hash: %+v", got)
		}
	})
}

// TestAccSCIMKeepsExistingPassword: a SCIM replace or patch of a user who
// has a password, with and without a password in the body, leaves the hash,
// internal_password_disabled, the realm and the administrator flag as they
// were, and the password still signs the user in.
func TestAccSCIMKeepsExistingPassword(t *testing.T) {
	eachBackend(t, func(t *testing.T, backend string) {
		w := newFirstSignIn(t, backend, "", nil)
		const password = "Kept-By-Its-Owner-1"
		w.adminCall(http.MethodPost, "/access/api/v2/users",
			`{"username":"keeper","email":"keeper@example.com","password":"`+password+`"}`, http.StatusCreated)
		before := w.stored("keeper")
		if len(before.PasswordHash) == 0 || before.InternalPasswordDisabled || before.SignInPending {
			t.Fatalf("the password user is stored %+v", before)
		}
		without := `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"userName":"keeper","emails":[{"value":"%s","type":"work"}]}`
		writes := map[string]func(){
			"PUT with a password": func() {
				scimOK(t, w.h, http.MethodPut, scimUsers+"/keeper", w.scim, scimUserBody("keeper", "put-with@scim.example"), http.StatusOK)
			},
			"PUT without a password": func() {
				scimOK(t, w.h, http.MethodPut, scimUsers+"/keeper", w.scim, strings.Replace(without, "%s", "put-without@scim.example", 1), http.StatusOK)
			},
			"PATCH with a password": func() {
				scimOK(t, w.h, http.MethodPatch, scimUsers+"/keeper", w.scim,
					scimPatch(`{"op":"replace","value":{"password":"`+scimSentPassword+`","emails":[{"value":"patch-with@scim.example","type":"work"}]}}`), http.StatusOK)
			},
			"PATCH without a password": func() {
				scimOK(t, w.h, http.MethodPatch, scimUsers+"/keeper", w.scim,
					scimPatch(`{"op":"replace","path":"emails[type eq \"work\"].value","value":"patch-without@scim.example"}`), http.StatusOK)
			},
		}
		for name, write := range writes {
			was := w.stored("keeper")
			write()
			after := w.stored("keeper")
			if after.Email == was.Email {
				t.Fatalf("the %s changed nothing", name)
			}
			if !bytes.Equal(after.PasswordHash, before.PasswordHash) || after.InternalPasswordDisabled || after.Realm != before.Realm ||
				after.Admin != before.Admin || after.SignInPending {
				t.Fatalf("the %s changed the account: %+v", name, after)
			}
			if rec := do(t, w.h, http.MethodGet, "/artifactory/api/repositories", basic("keeper", password), ""); rec.Code != http.StatusOK {
				t.Fatalf("after the %s the password answers %d", name, rec.Code)
			}
			if rec := do(t, w.h, http.MethodGet, "/artifactory/api/repositories", basic("keeper", scimSentPassword), ""); rec.Code != http.StatusUnauthorized {
				t.Fatalf("after the %s the password SCIM sent answers %d", name, rec.Code)
			}
		}
	})
}

// TestAccSCIMNoTakeover: a SCIM create for an existing name, in any letter
// case and whatever the realm, answers 409 and leaves the stored user as it
// was (owner decision 41).
func TestAccSCIMNoTakeover(t *testing.T) {
	ep := containertest.OpenLDAP(t)
	accesstest.SeedDirectory(t, ep)
	eachBackend(t, func(t *testing.T, backend string) {
		w := newFirstSignIn(t, backend, "", &ep, firstSAML, firstLDAP)
		// One user of each realm, each made the way that realm's users are.
		w.adminCall(http.MethodPost, "/access/api/v2/users",
			`{"username":"local-user","email":"local@example.com","password":"Local-user-pass-1"}`, http.StatusCreated)
		if !w.signIn(firstSAML, "saml-user") {
			t.Fatalf("SAML did not create its user: %d %s", w.last.Code, w.last.Body)
		}
		if !w.signIn(firstLDAP, firstUser) {
			t.Fatalf("the directory did not create its user: %d %s", w.last.Code, w.last.Body)
		}
		for name, realm := range map[string]string{"local-user": "internal", "saml-user": "saml", firstUser: "ldap"} {
			before := w.stored(name)
			if before.Realm != realm {
				t.Fatalf("%s is in the realm %q, want %q", name, before.Realm, realm)
			}
			for _, spelling := range []string{name, strings.ToUpper(name), strings.ToUpper(name[:1]) + name[1:]} {
				rec := scimCall(t, w.h, http.MethodPost, scimUsers, w.scim, scimUserBody(spelling, "taken-over@scim.example"))
				if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"uniqueness"`) {
					t.Fatalf("a create of %s over the %s user: %d %s", spelling, realm, rec.Code, rec.Body)
				}
				after := w.stored(name)
				// A sign-in in between may have moved the last login; the
				// create moves nothing else.
				was := before
				was.LastLoggedIn, after.LastLoggedIn = time.Time{}, time.Time{}
				if !reflect.DeepEqual(after, was) {
					t.Fatalf("the refused create of %s changed the %s user: %+v, was %+v", spelling, realm, after, was)
				}
			}
		}
		if got := w.refusals(0); len(got) != 0 {
			t.Fatalf("no user here is provisioned, yet the gate logged %+v", got)
		}
	})
}

// TestAccSCIMAdministratorIsNotLinked: a SAML sign-in under the name of a
// stored internal administrator is refused even when SAML is the designated
// provider (research 44, XR-04). SCIM cannot create the name either.
func TestAccSCIMAdministratorIsNotLinked(t *testing.T) {
	eachBackend(t, func(t *testing.T, backend string) {
		w := newFirstSignIn(t, backend, firstSAML, nil, firstSAML)
		w.adminCall(http.MethodPost, "/access/api/v2/users",
			`{"username":"boss","email":"boss@example.com","admin":true,"internal_password_disabled":true}`, http.StatusCreated)
		before := w.stored("boss")
		if !before.Admin || before.Realm != "internal" {
			t.Fatalf("the administrator is stored %+v", before)
		}
		if rec := scimCall(t, w.h, http.MethodPost, scimUsers, w.scim, scimUserBody("boss", "boss@scim.example")); rec.Code != http.StatusConflict {
			t.Fatalf("a SCIM create over the administrator: %d %s", rec.Code, rec.Body)
		}
		if w.signIn(firstSAML, "boss") {
			t.Fatal("SAML signed in as a stored internal administrator")
		}
		if after := w.stored("boss"); !reflect.DeepEqual(after, before) || w.subject(firstSAML, "boss") != "" {
			t.Fatalf("the refused sign-in changed the administrator: %+v, subject %q", after, w.subject(firstSAML, "boss"))
		}
		// Refused as an administrator, not as a pending user.
		if got := w.refusals(0); len(got) != 0 {
			t.Fatalf("the gate logged %+v", got)
		}
		// The provider does link a provisioned user in this world.
		w.provision(linkUser)
		if !w.signIn(firstSAML, linkUser) {
			t.Fatal("the designated provider refused a provisioned user")
		}
	})
}

// TestAccSCIMDeletedUserForgetsSubject: a user SCIM deletes and creates
// again has no bound subject, is pending again, and a token of the deleted
// user does not authenticate.
func TestAccSCIMDeletedUserForgetsSubject(t *testing.T) {
	eachBackend(t, func(t *testing.T, backend string) {
		w := newFirstSignIn(t, backend, firstSAML, nil, firstSAML)
		w.provision(linkUser)
		if !w.signIn(firstSAML, linkUser) {
			t.Fatal("the designated provider refused the provisioned user")
		}
		if w.subject(firstSAML, linkUser) == "" || w.stored(linkUser).SignInPending {
			t.Fatal("the first sign-in bound no subject or left the user pending")
		}
		tokens := map[string]string{"its own": approveAndRedeem(t, w.signedIn), "an administrator's": w.mint(linkUser)}
		for whose, token := range tokens {
			if rec := do(t, w.h, http.MethodGet, "/artifactory/api/repositories", bearerAuth(token), ""); rec.Code != http.StatusOK {
				t.Fatalf("%s token before the delete: %d", whose, rec.Code)
			}
		}
		if rec := scimCall(t, w.h, http.MethodDelete, scimUsers+"/"+linkUser, w.scim, ""); rec.Code != http.StatusNoContent {
			t.Fatalf("SCIM DELETE: %d %s", rec.Code, rec.Body)
		}
		if _, err := w.rt.Store.Users().Get(t.Context(), linkUser); !errors.Is(err, kernel.ErrNotFound) {
			t.Fatalf("the user after the delete: %v", err)
		}
		if u := w.provision(linkUser); !u.SignInPending || !u.LastLoggedIn.IsZero() {
			t.Fatalf("the user created again is stored %+v", u)
		}
		if _, err := w.rt.Store.ExternalSubjects().Subject(t.Context(), firstSAML, linkUser); !errors.Is(err, kernel.ErrNotFound) {
			t.Fatalf("the subject after the user was created again: %v", err)
		}
		for whose, token := range tokens {
			if rec := do(t, w.h, http.MethodGet, "/artifactory/api/repositories", bearerAuth(token), ""); rec.Code != http.StatusUnauthorized {
				t.Fatalf("%s token of the deleted user: %d", whose, rec.Code)
			}
		}
		// Another subject may now bind: the new user is nobody's yet.
		w.samlFormat = samlPersistent
		if !w.signIn(firstSAML, linkUser) {
			t.Fatal("the designated provider refused the user created again")
		}
	})
}

// TestAccSCIMMembershipOwnership: a member SCIM lists stays a member until
// SCIM removes it, whatever Crowd's override_all_groups_upon_login removes
// at the next sign-in (P22 ruling R11, SR-38).
func TestAccSCIMMembershipOwnership(t *testing.T) {
	eachBackend(t, func(t *testing.T, backend string) {
		w := newFirstSignInWith(t, backend, firstOptions{setting: firstCrowd, kinds: []string{firstCrowd}, crowdOverride: true})
		const user, admin = "own-user", "crowd-admin"
		owned := func(name string) []string {
			t.Helper()
			got, err := w.rt.Store.ExternalMemberships().Owned(t.Context(), firstCrowd, name)
			if err != nil {
				t.Fatal(err)
			}
			return got
		}
		// asserts sets the groups Crowd asserts for name and signs it in
		// afresh; it returns which of g1 to g4 the user is then in.
		asserts := func(name string, groups ...string) []string {
			t.Helper()
			w.crowd.AddUser(name, firstCrowdPassword, name+"@crowd.example", true, groups...)
			w.crowdFresh()
			if !w.signIn(firstCrowd, name) {
				t.Fatalf("Crowd refused %s: %d %s", name, w.last.Code, w.last.Body)
			}
			var in []string
			for _, g := range w.stored(name).Groups {
				if strings.HasPrefix(g, "g") && len(g) == 2 {
					in = append(in, g)
				}
			}
			slices.Sort(in)
			return in
		}
		// g3 is never written through SCIM: an administrator makes it.
		w.adminCall(http.MethodPost, "/access/api/v2/groups", `{"name":"g3"}`, http.StatusCreated)
		for _, g := range []string{"g1", "g2", "g4"} {
			w.scimPost(scimGroups, scimGroupBody(g))
		}
		w.provision(user)
		scimOK(t, w.h, http.MethodPut, scimGroupPath("g2"), w.scim, scimGroupBody("g2", user), http.StatusOK)

		// Crowd adds the user to g1 and g3 at sign-in and owns both. g2 is
		// SCIM's, and Crowd's assertion of it claims nothing.
		if got := asserts(user, "g1", "g2", "g3"); !slices.Equal(got, []string{"g1", "g2", "g3"}) {
			t.Fatalf("after the first sign-in the user is in %v", got)
		}
		if got := owned(user); !slices.Equal(got, []string{"g1", "g3"}) {
			t.Fatalf("Crowd owns %v", got)
		}
		// SCIM lists the user in g1. Crowd then asserts nothing.
		scimOK(t, w.h, http.MethodPut, scimGroupPath("g1"), w.scim, scimGroupBody("g1", user), http.StatusOK)
		if got := owned(user); !slices.Equal(got, []string{"g3"}) {
			t.Fatalf("after SCIM listed the member in g1 Crowd owns %v", got)
		}
		// The override removes g3, which SCIM never wrote (the control),
		// and leaves g1 and g2.
		if got := asserts(user); !slices.Equal(got, []string{"g1", "g2"}) {
			t.Fatalf("after Crowd stopped asserting, the user is in %v, want g1 and g2", got)
		}

		// SCIM removes the user from g2: a sign-in that does not assert g2
		// leaves it out, one that does adds it again (owner decision 42),
		// and that membership is then Crowd's to remove.
		if rec := scimCall(t, w.h, http.MethodPatch, scimGroupPath("g2"), w.scim,
			scimPatch(`{"op":"remove","path":"members[value eq \"`+user+`\"]"}`)); rec.Code != http.StatusNoContent {
			t.Fatalf("SCIM remove from g2: %d %s", rec.Code, rec.Body)
		}
		if got := asserts(user); !slices.Equal(got, []string{"g1"}) {
			t.Fatalf("after SCIM removed the member from g2, the user is in %v", got)
		}
		if got := asserts(user, "g2"); !slices.Equal(got, []string{"g1", "g2"}) {
			t.Fatalf("a sign-in that asserts g2 left the user in %v", got)
		}
		if got := asserts(user); !slices.Equal(got, []string{"g1"}) {
			t.Fatalf("after Crowd stopped asserting g2, the user is in %v", got)
		}

		// An administrator as a member of an ordinary group (owner decision
		// 49). Crowd creates it, so Crowd still signs it in once it is an
		// administrator.
		if got := asserts(admin, "g4"); !slices.Equal(got, []string{"g4"}) {
			t.Fatalf("after its first sign-in the Crowd user is in %v", got)
		}
		w.adminCall(http.MethodPatch, "/access/api/v2/users/"+admin, `{"admin":true}`, http.StatusOK)
		if u := w.stored(admin); u.Realm != "crowd" || !u.Admin || !slices.Equal(owned(admin), []string{"g4"}) {
			t.Fatalf("the Crowd administrator is stored %+v, Crowd owns %v", u, owned(admin))
		}
		scimOK(t, w.h, http.MethodPut, scimGroupPath("g4"), w.scim, scimGroupBody("g4", admin), http.StatusOK)
		if got := asserts(admin); !slices.Equal(got, []string{"g4"}) {
			t.Fatalf("after Crowd stopped asserting g4, the administrator is in %v", got)
		}
		if u := w.stored(admin); !u.Admin || u.Realm != "crowd" {
			t.Fatalf("the administrator after the sign-in: %+v", u)
		}
		var listed struct {
			Members []struct {
				Value string `json:"value"`
			} `json:"members"`
		}
		if err := json.Unmarshal(scimCall(t, w.h, http.MethodGet, scimGroupPath("g4"), w.scim, "").Body.Bytes(), &listed); err != nil ||
			len(listed.Members) != 1 || listed.Members[0].Value != admin {
			t.Fatalf("SCIM reads g4 as %+v: %v", listed, err)
		}
	})
}
