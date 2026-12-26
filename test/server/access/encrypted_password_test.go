package access_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/kernel"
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
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "needs a password login") {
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
	})
}
