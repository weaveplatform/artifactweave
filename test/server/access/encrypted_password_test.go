package access_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/pkg/containertest"
)

// TestAccEncryptedPasswordNeedsPasswordLogin: a user with no password, whom
// HTTP SSO's header signed in, is refused an encrypted password, and none
// is stored for it (#2733; decision 0005: "Only a password login may ask
// for one"). The route used to answer 200 with a value that Basic then
// answered 401 for, since an encrypted password stands for a password the
// user must have. That a password login is still issued one that works is
// TestAccEncryptedPasswordFollowsThePassword's to prove.
func TestAccEncryptedPasswordNeedsPasswordLogin(t *testing.T) {
	eachBackend(t, func(t *testing.T, backend string) {
		w := newFirstSignInWith(t, backend, firstOptions{setting: firstHTTPSSO, kinds: []string{firstHTTPSSO}})
		const name = "no-password"
		w.provision(name)
		if !w.signIn(firstHTTPSSO, name) {
			t.Fatalf("HTTP SSO did not sign the provisioned user in: %d %s", w.last.Code, w.last.Body)
		}
		if u := w.stored(name); len(u.PasswordHash) != 0 || !u.InternalPasswordDisabled {
			t.Fatalf("the user has a password: %+v", u)
		}

		// The header signs the user in on this route as on any other, so
		// the refusal below is the route's and not the sign-in's.
		rec := w.proxied(name, encryptedPath)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "needs a login with the internal password") {
			t.Fatalf("encryptedPassword for a user HTTP SSO signed in: %d %s", rec.Code, rec.Body)
		}
		stored, _, err := w.rt.Store.Tokens().List(t.Context(), accesstest.TokenFilter{Purpose: "encrypted_password"}, kernel.Page{Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		for _, tok := range stored {
			if strings.HasSuffix(tok.Subject, "/users/"+name) {
				t.Fatalf("an encrypted password is stored for %s: token %s", name, tok.ID)
			}
		}
		if ids := w.tokenIDs(name); len(ids) != 0 {
			t.Fatalf("the refused request left the tokens %v", ids)
		}
		// The user is still signed in by the header afterwards.
		if again := w.proxied(name, "/artifactory/api/repositories"); again.Code != http.StatusOK {
			t.Fatalf("after the refusal the header signs in %d", again.Code)
		}

		// With an internal password too, the header still proves only the
		// proxy's word: the password itself must be presented.
		w.adminCall(http.MethodPut, internalSwitch, `{"enabled":true}`, http.StatusOK)
		w.adminCall(http.MethodPatch, "/access/api/v2/users/"+name,
			`{"password":"`+revPassword+`","internal_password_disabled":false}`, http.StatusOK)
		if rec := w.proxied(name, encryptedPath); rec.Code != http.StatusBadRequest {
			t.Fatalf("encryptedPassword for the header of a user with a password: %d %s", rec.Code, rec.Body)
		}
		if rec := do(t, w.h, http.MethodGet, encryptedPath, basic(name, revPassword), ""); rec.Code != http.StatusOK {
			t.Fatalf("encryptedPassword for that password: %d %s", rec.Code, rec.Body)
		}
	})
}

// TestAccEncryptedPasswordNeedsInternalPassword: a user whose password a
// directory proves, LDAP's or Crowd's, signs in with a user name and
// password and is still refused an encrypted password, and none is stored
// (#2733). Such a user stores no password, and Basic accepts an encrypted
// password only for a user whose internal password is set, so the value
// could never be used. The sign-in itself keeps working afterwards.
func TestAccEncryptedPasswordNeedsInternalPassword(t *testing.T) {
	ep := containertest.OpenLDAP(t)
	accesstest.SeedDirectory(t, ep)
	eachBackend(t, func(t *testing.T, backend string) {
		for name, tc := range map[string]struct{ provider, password string }{
			"ldap":  {firstLDAP, accesstest.Alice.Password},
			"crowd": {firstCrowd, firstCrowdPassword},
		} {
			t.Run(name, func(t *testing.T) {
				w := newFirstSignIn(t, backend, tc.provider, &ep, tc.provider)
				w.provision(firstUser)
				if !w.signIn(tc.provider, firstUser) {
					t.Fatalf("the directory did not sign the provisioned user in: %d %s", w.last.Code, w.last.Body)
				}
				if u := w.stored(firstUser); len(u.PasswordHash) != 0 {
					t.Fatalf("the user stores a password: %+v", u)
				}
				creds := basic(firstUser, tc.password)
				rec := do(t, w.h, http.MethodGet, encryptedPath, creds, "")
				if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "needs a login with the internal password") {
					t.Fatalf("encryptedPassword for a directory user: %d %s", rec.Code, rec.Body)
				}
				// Nor do the routes that write it into a client's settings
				// hand one out, or the password in its place.
				for _, path := range []string{"/artifactory/api/npm/auth", "/artifactory/api/docker/any-local/v1/auth"} {
					rec := do(t, w.h, http.MethodGet, path, creds, "")
					if rec.Code != http.StatusBadRequest ||
						!strings.Contains(rec.Body.String(), "needs a login with the internal password; log in with an access token instead") {
						t.Fatalf("%s for a directory user: %d %s", path, rec.Code, rec.Body)
					}
				}
				stored, _, err := w.rt.Store.Tokens().List(
					t.Context(), accesstest.TokenFilter{Purpose: "encrypted_password"}, kernel.Page{Limit: 100},
				)
				if err != nil {
					t.Fatal(err)
				}
				if len(stored) != 0 {
					t.Fatalf("the refused request stored the encrypted passwords %+v", stored)
				}
				if again := do(t, w.h, http.MethodGet, "/artifactory/api/repositories", creds, ""); again.Code != http.StatusOK {
					t.Fatalf("after the refusal the directory signs in %d", again.Code)
				}
			})
		}
	})
}
