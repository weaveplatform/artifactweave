package access_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/core/token"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
)

// TestAccRefreshAsksForTheReplacedToken: a refresh token alone refreshes
// nothing, on every store. The Access route takes it beside a Bearer token of
// the same user, or the expired token it replaces; the legacy one beside the
// access_token it was issued with. A refused refresh uses up no token, and
// an accepted one works once. Captured on JFrog 7.184.0, but for the
// messages of a token that is not the refresh token's own.
func TestAccRefreshAsksForTheReplacedToken(t *testing.T) {
	for _, backend := range []string{"inmem", "sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			db := openUserStore(t, backend)
			checkRefreshCredentials(t, db, userStoreRouter(t, db))
		})
	}
}

func checkRefreshCredentials(t *testing.T, db userStore, h http.Handler) {
	t.Helper()
	const (
		access = "/access/api/v1/tokens"
		// The answers' messages.
		none      = "Authentication required"
		noneThere = "Authentication is required"
		bad       = "Bad Credentials"
		invalid   = "The refresh token is not valid"
		otherUser = "The authenticated user must match the user of the access token being refreshed"
	)
	storeUser(t, h, "ann")
	// issuer's tokens last an hour, from the time its clock shows: two hours
	// back, they have expired and are still within the refresh grace.
	issuer := func(ago time.Duration) (*token.Service, func(user string) token.Issued) {
		svc, err := token.New(t.Context(), db, token.Options{
			KeyBits: 1024, Now: func() time.Time { return time.Now().Add(-ago) },
		})
		if err != nil {
			t.Fatal(err)
		}
		hour := time.Hour
		return svc, func(user string) token.Issued {
			t.Helper()
			out, err := svc.Issue(t.Context(), token.Request{
				Username: user, Refreshable: true, ExpiresIn: &hour, ByAdmin: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			return out
		}
	}
	_, live := issuer(0)
	earlier, past := issuer(2 * time.Hour)
	own, spare, admins := live("ann"), live("ann"), live("admin")
	expired, expiredToo, expiredAdmins := past("ann"), past("ann"), past("admin")
	revoked, legacyLive := past("ann"), live("ann")
	// Revoked while it was valid: the API finds no expired token to revoke.
	if err := earlier.Revoke(t.Context(), revoked.Record.ID); err != nil {
		t.Fatal(err)
	}

	// grant is the form of a refresh of tok, with accessToken beside it
	// unless it is empty.
	grant := func(tok token.Issued, accessToken string) string {
		f := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tok.RefreshToken}}
		if accessToken != "" {
			f.Set("access_token", accessToken)
		}
		return f.Encode()
	}
	post := func(path, bearer, form string) *httptest.ResponseRecorder {
		t.Helper()
		creds := map[string]string(nil)
		if bearer != "" {
			creds = bearerAuth(bearer)
		}
		return do(t, h, http.MethodPost, path, formAs(creds), form)
	}
	refuse := func(what, path, bearer, form string, want int, message string) {
		t.Helper()
		rec := post(path, bearer, form)
		mustStatus(t, rec, want, what)
		errs, _ := decodeObject(t, rec.Body.String())["errors"].([]any)
		if len(errs) != 1 {
			t.Fatalf("%s: %s", what, rec.Body)
		}
		if got, _ := errs[0].(map[string]any); got["message"] != message {
			t.Fatalf("%s: message %q, want %q", what, got["message"], message)
		}
	}

	withoutCredentials := func(when string) {
		t.Helper()
		refuse(when+": no credentials", access, "", grant(own, ""), http.StatusUnauthorized, none)
		refuse(when+": the access token in the form alone", access, "", grant(own, own.AccessToken),
			http.StatusUnauthorized, none)
		refuse(when+": an unknown grant without credentials", access, "", "grant_type=password",
			http.StatusUnauthorized, none)
		refuse(when+": the legacy route without the access token", legacyTokenPath, "", grant(own, ""),
			http.StatusUnauthorized, noneThere)
	}
	withoutCredentials("anonymous access off")
	if err := db.Settings().Put(t.Context(), settings.SettingAnonymousAccess, true); err != nil {
		t.Fatal(err)
	}
	withoutCredentials("anonymous access on")
	if err := db.Settings().Put(t.Context(), settings.SettingAnonymousAccess, false); err != nil {
		t.Fatal(err)
	}

	refuse("another user's token", access, admins.AccessToken, grant(own, ""), http.StatusForbidden, otherUser)
	refuse("another user's expired token", access, expiredAdmins.AccessToken, grant(expired, ""),
		http.StatusForbidden, otherUser)
	refuse("another expired token of the user", access, expiredToo.AccessToken, grant(expired, ""),
		http.StatusBadRequest, invalid)
	refuse("a revoked expired token", access, revoked.AccessToken, grant(revoked, ""),
		http.StatusUnauthorized, bad)
	refuse("a revoked expired token for another", access, revoked.AccessToken, grant(expired, ""),
		http.StatusUnauthorized, bad)
	refuse("the legacy route with another token of the user", legacyTokenPath, "",
		grant(own, spare.AccessToken), http.StatusBadRequest, invalid)
	refuse("the legacy route with another user's token", legacyTokenPath, "",
		grant(own, admins.AccessToken), http.StatusBadRequest, invalid)
	refuse("the legacy route with a revoked token", legacyTokenPath, "",
		grant(revoked, revoked.AccessToken), http.StatusUnauthorized, bad)

	// The expired token is good for nothing but its own refresh.
	refuse("an expired token that creates", access, expired.AccessToken, "scope=applied-permissions/user",
		http.StatusUnauthorized, none)
	refuse("an expired token on the legacy route", legacyTokenPath, expired.AccessToken,
		grant(expired, expired.AccessToken), http.StatusUnauthorized, bad)
	for _, path := range []string{access, access + "/me", "/artifactory/api/repositories"} {
		mustStatus(t, do(t, h, http.MethodGet, path, bearerAuth(expired.AccessToken), ""),
			http.StatusUnauthorized, "an expired token at "+path)
	}

	// No refusal used a token up: each refreshes now, and works once.
	mustStatus(t, do(t, h, http.MethodGet, access+"/me", bearerAuth(own.AccessToken), ""),
		http.StatusOK, "the token after the refusals")
	for _, c := range []struct {
		what, path, bearer, form string
		// again is the second answer, which a Bearer token the refresh
		// revoked gets before its refresh token is looked at.
		again   int
		message string
	}{
		{"the token itself", access, own.AccessToken, grant(own, ""), http.StatusUnauthorized, bad},
		{"the expired token itself", access, expired.AccessToken, grant(expired, ""), http.StatusUnauthorized, bad},
		{"any token of the user", access, spare.AccessToken, grant(expiredToo, ""), http.StatusBadRequest, invalid},
		{
			"the legacy pair", legacyTokenPath, "", grant(legacyLive, legacyLive.AccessToken),
			http.StatusUnauthorized, bad,
		},
		{
			"the expired legacy pair", legacyTokenPath, "", grant(expiredAdmins, expiredAdmins.AccessToken),
			http.StatusUnauthorized, bad,
		},
	} {
		rec := post(c.path, c.bearer, c.form)
		mustStatus(t, rec, http.StatusOK, c.what)
		next, _ := decodeObject(t, rec.Body.String())["access_token"].(string)
		mustStatus(t, do(t, h, http.MethodGet, access+"/me", bearerAuth(next), ""),
			http.StatusOK, c.what+": the new token")
		refuse(c.what+", a second time", c.path, c.bearer, c.form, c.again, c.message)
	}
}
