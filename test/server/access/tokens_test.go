package access_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/access/core/token"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// allowBasicTokens turns token.allow_basic_auth on, for a fixture whose
// tests mint their tokens with the admin's password.
func allowBasicTokens(c *Config) { c.AllowBasicAuthTokens = true }

// mintAdmin creates a token through the Access API as admin, with the
// admin's password: the fixture needs allowBasicTokens.
func mintAdmin(t *testing.T, h http.Handler, body string) map[string]any {
	t.Helper()
	rec := do(t, h, http.MethodPost, "/access/api/v1/tokens", jsonAs(basic("admin", "pw")), body)
	if rec.Code != http.StatusOK {
		t.Fatalf("create %s: %d %s", body, rec.Code, rec.Body)
	}
	return decodeObject(t, rec.Body.String())
}

// storeUser stores a user of the name through the user API.
func storeUser(t *testing.T, h http.Handler, name string) {
	t.Helper()
	mustStatus(t, do(t, h, http.MethodPut, "/artifactory/api/security/users/"+name, jsonAs(basic("admin", "pw")),
		`{"email":"`+name+`@example.com","password":"Stored-pass-1"}`), http.StatusCreated, "store "+name)
}

// The legacy refresh reaches the exchange with no verified user, so policy
// must also be enforced inside rotation without consuming the credential.
func TestAccRestrictedTokenRefresh(t *testing.T) {
	for _, path := range []string{"/access/api/v1/tokens", legacyTokenPath} {
		t.Run(path, func(t *testing.T) {
			h := tokenFixture(t, allowBasicTokens)
			first := mintAdmin(t, h, `{"username":"user","refreshable":true,"expires_in":86400}`)
			access, _ := first["access_token"].(string)
			refresh, _ := first["refresh_token"].(string)
			grant := url.Values{
				"grant_type": {
					"refresh_token",
				},
				"refresh_token": {refresh},
				"access_token":  {access},
			}.Encode()
			creds := bearerAuth(access)
			if path == legacyTokenPath {
				creds = nil
			}
			wantStatus(t, do(t, h, http.MethodPut, apiRestrictionPath+"user",
				jsonAs(basic("admin", "pw")), restrictionBody()), http.StatusOK)
			wantStatus(t, do(t, h, http.MethodPost, path, formAs(creds), grant), http.StatusForbidden)
			// An unrestricted administrator also cannot mint for the restricted subject.
			wantStatus(t, do(t, h, http.MethodPost, "/access/api/v1/tokens",
				jsonAs(basic("admin", "pw")), `{"username":"user"}`), http.StatusForbidden)
			wantStatus(t, do(t, h, http.MethodDelete, apiRestrictionPath+"user",
				basic("admin", "pw"), ""), http.StatusNoContent)
			wantStatus(t, do(t, h, http.MethodPost, path, formAs(creds), grant), http.StatusOK)
		})
	}
}

// TestAccScopedTokenLifecycle is the artifactory_scoped_token resource's flow:
// create answers 200 with token_id, the id reads back, revocation answers
// 200, and the read then answers 404 so the resource leaves state.
func TestAccScopedTokenLifecycle(t *testing.T) {
	h := tokenFixture(t, allowBasicTokens)
	storeUser(t, h, "svc")
	created := mintAdmin(t, h, `{"username":"svc","scope":"applied-permissions/user",`+
		`"expires_in":86400,"description":"terraform","include_reference_token":true,"project_key":""}`)
	id, _ := created["token_id"].(string)
	if id == "" || created["token_type"] != "Bearer" || created["expires_in"] != float64(86400) ||
		!strings.HasPrefix(
			created["reference_token"].(string),
			"cmVmd",
		) { //nolint:forcetypeassert // fixture
		t.Fatalf("created %v", created)
	}
	rec := do(t, h, http.MethodGet, "/access/api/v1/tokens/"+id, basic("admin", "pw"), "")
	got := decodeObject(t, rec.Body.String())
	if rec.Code != http.StatusOK || got["description"] != "terraform" ||
		!strings.HasSuffix(
			got["subject"].(string),
			"/users/svc",
		) { //nolint:forcetypeassert // fixture
		t.Fatalf("read: %d %s", rec.Code, rec.Body)
	}
	if rec := do(
		t,
		h,
		http.MethodDelete,
		"/access/api/v1/tokens/"+id,
		basic("admin", "pw"),
		"",
	); rec.Code != http.StatusOK {
		t.Fatalf("revoke: %d %s", rec.Code, rec.Body)
	}
	if rec := do(
		t,
		h,
		http.MethodGet,
		"/access/api/v1/tokens/"+id,
		basic("admin", "pw"),
		"",
	); rec.Code != http.StatusNotFound {
		t.Fatalf("read after revoke: %d", rec.Code)
	}
}

// TestAccTokenListOmitsNonRevocable: Artifactory keeps no record of tokens
// shorter than the revocable threshold, so the list leaves them out, while
// a forced-revocable or refreshable one of the same lifetime is listed.
func TestAccTokenListOmitsNonRevocable(t *testing.T) {
	h := tokenFixture(t, allowBasicTokens)
	short := mintAdmin(t, h, `{"expires_in":600}`)
	forced := mintAdmin(t, h, `{"expires_in":600,"force_revocable":true}`)
	refreshable := mintAdmin(t, h, `{"expires_in":600,"refreshable":true}`)
	rec := do(t, h, http.MethodGet, "/access/api/v1/tokens", basic("admin", "pw"), "")
	body := rec.Body.String()
	listed := func(tok map[string]any) bool {
		id, _ := tok["token_id"].(string)
		return strings.Contains(body, id)
	}
	if rec.Code != http.StatusOK || listed(short) || !listed(forced) || !listed(refreshable) {
		t.Fatalf("list: %s", body)
	}
	// user sees only their own seeded token.
	rec = do(t, h, http.MethodGet, "/access/api/v1/tokens", basic("user", "pw"), "")
	if !strings.Contains(rec.Body.String(), "user-token") ||
		strings.Contains(rec.Body.String(), "admin-token") {
		t.Fatalf("user's list: %s", rec.Body)
	}
	legacy := do(t, h, http.MethodGet, "/artifactory/api/security/token", basic("admin", "pw"), "")
	if !strings.Contains(
		legacy.Body.String(),
		forced["token_id"].(string),
	) { //nolint:forcetypeassert // fixture
		t.Fatalf("legacy list: %s", legacy.Body)
	}
}

// TestAccLegacyTokenListAndRevokeAdminOnly: the legacy list and revoke are
// admin only (#382). A user is refused even for their own token, which
// survives and stays revocable through the Access API; an administrator
// lists every user's tokens and revokes any of them.
func TestAccLegacyTokenListAndRevokeAdminOnly(t *testing.T) {
	h := tokenFixture(t)
	const legacy = "/artifactory/api/security/token"
	user, admin := basic("user", "pw"), basic("admin", "pw")

	mustStatus(t, do(t, h, http.MethodGet, legacy, user, ""), 403, "user's legacy list")
	rec := do(t, h, http.MethodGet, legacy, admin, "")
	mustStatus(t, rec, 200, "admin's legacy list")
	if body := rec.Body.String(); !strings.Contains(body, `"user-token"`) ||
		!strings.Contains(body, `"admin-token"`) {
		t.Fatalf("admin's legacy list lacks a user's token: %s", body)
	}

	revoke := func(who map[string]string) *httptest.ResponseRecorder {
		return do(t, h, http.MethodPost, legacy+"/revoke", formAs(who), "token_id=user-token")
	}
	mustStatus(t, revoke(user), 403, "user's legacy revoke of their own token")
	mustStatus(t, do(t, h, http.MethodGet, "/access/api/v1/tokens/user-token", user, ""), 200,
		"the token after a refused revoke")
	rec = revoke(admin)
	if rec.Code != http.StatusOK || rec.Body.String() != "Token revoked" {
		t.Fatalf("admin's legacy revoke: %d %s", rec.Code, rec.Body)
	}
	mustStatus(t, do(t, h, http.MethodGet, "/access/api/v1/tokens/user-token", admin, ""), 404,
		"the token after the admin's revoke")
}

// TestAccTokenRefreshAndRevokeByValue: a refresh revokes the token it
// replaces; revocation by value answers the id and the token stops working.
func TestAccTokenRefreshAndRevokeByValue(t *testing.T) {
	h := tokenFixture(t, allowBasicTokens)
	first := mintAdmin(t, h, `{"refreshable":true,"expires_in":86400}`)
	access, _ := first["access_token"].(string)
	if rec := do(
		t,
		h,
		http.MethodGet,
		"/access/api/v1/tokens/me",
		bearerAuth(access),
		"",
	); rec.Code != http.StatusOK {
		t.Fatalf("me with the token: %d %s", rec.Code, rec.Body)
	}
	rec := do(
		t,
		h,
		http.MethodPost,
		"/access/api/v1/tokens",
		formAs(bearerAuth(access)),
		url.Values{
			"grant_type":    {"refresh_token"},
			"refresh_token": {first["refresh_token"].(string)},
		}.Encode(),
	) //nolint:forcetypeassert // fixture
	if rec.Code != http.StatusOK {
		t.Fatalf("refresh: %d %s", rec.Code, rec.Body)
	}
	second := decodeObject(t, rec.Body.String())
	if rec := do(
		t,
		h,
		http.MethodGet,
		"/access/api/v1/tokens/me",
		bearerAuth(access),
		"",
	); rec.Code != http.StatusUnauthorized {
		t.Fatalf("the refreshed token still works: %d", rec.Code)
	}
	next, _ := second["access_token"].(string)
	rec = do(t, h, http.MethodDelete, "/access/api/v1/tokens/revoke", jsonAs(basic("admin", "pw")),
		`{"token":"`+next+`"}`)
	if rec.Code != http.StatusOK ||
		decodeObject(t, rec.Body.String())["revoked_token_id"] != second["token_id"] {
		t.Fatalf("revoke by value: %d %s", rec.Code, rec.Body)
	}
	if rec := do(
		t,
		h,
		http.MethodGet,
		"/access/api/v1/tokens/me",
		bearerAuth(next),
		"",
	); rec.Code != http.StatusUnauthorized {
		t.Fatalf("a revoked token still works: %d", rec.Code)
	}
}

// TestAccAccessTokenWithPassword: a password creates and refreshes no token
// through the Access API until token.allow_basic_auth is on (#385), and is
// answered as Access answers Basic credentials it does not take
// (TestAccAccessAPITakesNoBasic). The legacy route and a Bearer token are
// not affected.
func TestAccAccessTokenWithPassword(t *testing.T) {
	const legacy = "/artifactory/api/security/token"
	off := tokenFixture(t)
	create := func(h http.Handler, hdr map[string]string, body string) *httptest.ResponseRecorder {
		return do(t, h, http.MethodPost, "/access/api/v1/tokens", jsonAs(hdr), body)
	}
	password := basic("user", "pw")
	for _, user := range []string{"admin", "user"} {
		rec := create(off, basic(user, "pw"), `{}`)
		if rec.Code != http.StatusUnauthorized ||
			!strings.Contains(rec.Body.String(), "Unsupported authentication method Basic") {
			t.Fatalf("%s's password: %d %s", user, rec.Code, rec.Body)
		}
	}
	rec := do(t, off, http.MethodPost, legacy, formAs(password), "username=user&refreshable=true")
	if rec.Code != http.StatusOK {
		t.Fatalf("the legacy route with a password: %d %s", rec.Code, rec.Body)
	}
	issued := decodeObject(t, rec.Body.String())
	access, _ := issued["access_token"].(string)
	refresh, _ := issued["refresh_token"].(string)
	if rec := create(off, bearerAuth(access), `{}`); rec.Code != http.StatusOK {
		t.Fatalf("a Bearer token: %d %s", rec.Code, rec.Body)
	}
	if rec := create(off, basic("user", access), `{}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("a token as the Basic password: %d %s", rec.Code, rec.Body)
	}
	grant := `{"grant_type":"refresh_token","refresh_token":"` + refresh + `"}`
	if rec := create(off, password, grant); rec.Code != http.StatusUnauthorized {
		t.Fatalf("a refresh beside a password: %d %s", rec.Code, rec.Body)
	}
	if rec := create(off, bearerAuth(access), grant); rec.Code != http.StatusOK {
		t.Fatalf("a refresh beside a Bearer token: %d %s", rec.Code, rec.Body)
	}
	on := tokenFixture(t, allowBasicTokens)
	rec = create(on, password, `{}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("a password with token.allow_basic_auth on: %d %s", rec.Code, rec.Body)
	}
	own, _ := decodeObject(t, rec.Body.String())["access_token"].(string)
	if rec := create(on, basic("user", own), `{}`); rec.Code != http.StatusOK {
		t.Fatalf("a token as the Basic password with token.allow_basic_auth on: %d %s", rec.Code, rec.Body)
	}
}

// TestAccTokenCreateRules: the JFrog CLI's form body is accepted; a token whose
// scope is narrower than its user's identity cannot mint a broader one.
func TestAccTokenCreateRules(t *testing.T) {
	h := tokenFixture(t, allowBasicTokens)
	rec := do(t, h, http.MethodPost, "/access/api/v1/tokens", formAs(basic("user", "pw")),
		"scope=applied-permissions/user&expires_in=3600")
	if rec.Code != http.StatusOK {
		t.Fatalf("form create: %d %s", rec.Code, rec.Body)
	}
	groups := mintAdmin(t, h, `{"scope":"applied-permissions/groups:readers"}`)
	rec = do(
		t,
		h,
		http.MethodPost,
		"/access/api/v1/tokens",
		jsonAs(
			bearerAuth(groups["access_token"].(string)),
		),
		`{}`,
	) //nolint:forcetypeassert // fixture
	if rec.Code != http.StatusForbidden {
		t.Fatalf("a group-scoped token minted an identity token: %d %s", rec.Code, rec.Body)
	}
	identity := mintAdmin(t, h, `{}`)
	rec = do(
		t,
		h,
		http.MethodPost,
		"/access/api/v1/tokens",
		jsonAs(
			bearerAuth(identity["access_token"].(string)),
		),
		`{"username":"user"}`,
	) //nolint:forcetypeassert // fixture
	if rec.Code != http.StatusOK {
		t.Fatalf("an admin identity token mints for others: %d %s", rec.Code, rec.Body)
	}
	// Only an administrator may mint a token that never expires: 0 from
	// anyone else means the default lifetime (TestAccUserZeroExpiryIsTheDefault).
	rec = do(t, h, http.MethodPost, "/access/api/v1/tokens", jsonAs(basic("user", "pw")),
		`{"expires_in":0}`)
	if got := decodeObject(t, rec.Body.String())["expires_in"]; rec.Code != http.StatusOK ||
		got != float64(31536000) {
		t.Fatalf("a user's token for 0 s: %d %s", rec.Code, rec.Body)
	}
	// The legacy route holds a non-administrator to more than 0 and at most
	// 365 days, refused as 7.161.26's TokenResource turns
	// AccessServiceImpl.assertValidExpiresInForNonAdmin's refusal: 400 and
	// an OAuth error body.
	for expiresIn, want := range map[string]int{"0": 400, "31536001": 400, "31536000": 200, "60": 200} {
		rec = do(t, h, http.MethodPost, "/artifactory/api/security/token", formAs(basic("user", "pw")),
			"expires_in="+expiresIn)
		if rec.Code != want {
			t.Fatalf("a user's legacy token for %s s: %d %s", expiresIn, rec.Code, rec.Body)
		}
		if want != 400 {
			continue
		}
		if got, wantBody := rec.Body.String(), `{"error":"invalid_request","error_description":`+
			`"The user: 'user' can only create user token with expires in larger than 0 and smaller than `+
			`31536000 seconds (requested: `+expiresIn+`)"}`; strings.TrimSpace(got) != wantBody {
			t.Fatalf("a user's legacy token for %s s: %s, want %s", expiresIn, got, wantBody)
		}
	}
	if rec = do(t, h, http.MethodPost, "/artifactory/api/security/token", formAs(basic("admin", "pw")),
		"expires_in=0"); rec.Code != http.StatusOK {
		t.Fatalf("an administrator's never-expiring legacy token: %d %s", rec.Code, rec.Body)
	}
	// The legacy route's other non-administrator refusals are 7.161.26's
	// AccessServiceImpl.assertNonAdminUserCanCreateToken checks, answered
	// the same way and in its order: another user before a scope, a scope
	// before the lifetime.
	userGroups := mintAdmin(t, h, `{"username":"user","scope":"applied-permissions/groups:readers"}`)
	for name, c := range map[string]struct {
		auth map[string]string
		form string
		want string
	}{
		"another user": {
			basic("user", "pw"), "username=admin&expires_in=0",
			"The user: 'user' can only create user token(s) for themselves (requested: admin)",
		},
		"the legacy admin scope": {
			basic("user", "pw"), "scope=api:*+jfrt@01234567-89ab-4cde-8f01-23456789abcd:admin&expires_in=0",
			"Logged in user cannot request token with scope: jfrt@01234567-89ab-4cde-8f01-23456789abcd:admin",
		},
		"a group the user is not in": {
			basic("user", "pw"), "scope=member-of-groups:ops&expires_in=0",
			"The user: 'user' is not a member of the following groups: ops",
		},
		"the user scope from a token without it": {
			bearerAuth(userGroups["access_token"].(string)), //nolint:forcetypeassert // fixture
			"scope=applied-permissions/user&expires_in=0",
			"user cannot create token with 'applied-permissions/user' if it not exists in authentication token",
		},
		"a negative lifetime": {
			basic("user", "pw"), "expires_in=-5",
			"The user: 'user' can only create user token with expires in larger than 0 and smaller than " +
				"31536000 seconds (requested: -5)",
		},
	} {
		rec = do(t, h, http.MethodPost, "/artifactory/api/security/token", formAs(c.auth), c.form)
		want := `{"error":"invalid_request","error_description":"` + c.want + `"}`
		if rec.Code != http.StatusBadRequest || strings.TrimSpace(rec.Body.String()) != want {
			t.Errorf("%s: %d %s, want 400 %s", name, rec.Code, rec.Body, want)
		}
	}
	// The Access route keeps its own answers to the same requests.
	if rec = do(t, h, http.MethodPost, "/access/api/v1/tokens", jsonAs(basic("user", "pw")),
		`{"username":"admin"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("another user on the Access route: %d %s", rec.Code, rec.Body)
	}
	if rec = do(t, h, http.MethodPost, "/access/api/v1/tokens", jsonAs(basic("user", "pw")),
		`{"expires_in":31536001}`); rec.Code != http.StatusOK {
		t.Fatalf("the Access route has no cap for a user: %d %s", rec.Code, rec.Body)
	}
	if never := mintAdmin(t, h, `{"expires_in":0}`); never["expires_in"] != float64(0) {
		t.Fatalf("an administrator's never-expiring token: %v", never)
	}
	// applied-permissions/admin is an administrator's whatever its subject,
	// so only an administrator may mint it; with a concrete service ID the
	// legacy form answers 7.x's 400 above.
	for _, path := range []string{"/access/api/v1/tokens", legacyTokenPath} {
		rec = do(t, h, http.MethodPost, path, formAs(basic("user", "pw")), "scope=applied-permissions/admin")
		if rec.Code != http.StatusForbidden {
			t.Fatalf("a user's admin-scoped token from %s: %d %s", path, rec.Code, rec.Body)
		}
	}
}

// TestAccLegacyAdminScopeNamesThisInstance: an administrator's legacy admin
// scope is for this instance's own service id. Another instance's and a
// pattern of ids are refused and give no token (captured on JFrog 7.184.0).
func TestAccLegacyAdminScopeNamesThisInstance(t *testing.T) {
	h := tokenFixture(t)
	admin := basic("admin", "pw")
	const own = "jfrt@01234567-89ab-4cde-8f01-23456789abcd"
	create := func(scope string) *httptest.ResponseRecorder {
		t.Helper()
		return do(t, h, http.MethodPost, legacyTokenPath, formAs(admin),
			url.Values{"username": {"user"}, "scope": {scope}, "expires_in": {"86400"}}.Encode())
	}
	list := func() string {
		t.Helper()
		rec := do(t, h, http.MethodGet, legacyTokenPath, admin, "")
		mustStatus(t, rec, http.StatusOK, "list the tokens")
		return rec.Body.String()
	}
	before := list()
	for scope, want := range map[string]string{
		"jfrt@01aaaaaaaaaaaaaaaaaaaaaaaa:admin": "Admin can create token with admin privileges only on this " +
			"Artifactory instance: " + own + " (requested: jfrt@01aaaaaaaaaaaaaaaaaaaaaaaa)",
		"jfrt@*:admin":       "Unaccepted scope: 'jfrt@*:admin'",
		"api:* jfrt@*:admin": "Unaccepted scope: 'jfrt@*:admin'",
	} {
		rec := create(scope)
		if body := `{"error":"invalid_request","error_description":"` + want + `"}`; rec.Code != http.StatusBadRequest ||
			strings.TrimSpace(rec.Body.String()) != body {
			t.Errorf("%s: %d %s, want 400 %s", scope, rec.Code, rec.Body, body)
		}
	}
	if after := list(); after != before {
		t.Fatalf("a refused scope stored a token: %s, was %s", after, before)
	}
	rec := create(own + ":admin")
	mustStatus(t, rec, http.StatusOK, "this instance's admin scope")
	tok, _ := decodeObject(t, rec.Body.String())["access_token"].(string)
	mustStatus(t, do(t, h, http.MethodGet, "/artifactory/api/security/users", bearerAuth(tok), ""),
		http.StatusOK, "the admin-scoped token")
}

// TestAccLegacyTokenRefusesReferenceCaller: the legacy create and refresh
// refuse a caller that authenticated with a reference token, as Bearer, as
// the Basic password or as the API key header, administrators included, as
// 7.161.26's TokenResource.assertNotReferenceToken does by default. The
// same caller's JWT and the Access route are not affected.
func TestAccLegacyTokenRefusesReferenceCaller(t *testing.T) {
	h := tokenFixture(t, allowBasicTokens)
	minted := mintAdmin(t, h, `{"include_reference_token":true,"refreshable":true}`)
	ref, _ := minted["reference_token"].(string)
	jwt, _ := minted["access_token"].(string)
	refresh, _ := minted["refresh_token"].(string)
	if ref == "" || refresh == "" {
		t.Fatalf("mint: %v", minted)
	}
	const legacy = "/artifactory/api/security/token"
	const want = `{"error":"invalid_request","error_description":"This endpoint does not support reference ` +
		`tokens as the bearer credential. Use the Access API to create or refresh tokens."}`
	for name, c := range map[string]struct {
		auth map[string]string
		form string
	}{
		"bearer":         {bearerAuth(ref), "username=admin"},
		"basic password": {basic("admin", ref), "username=admin"},
		"api key":        {map[string]string{"X-JFrog-Art-Api": ref}, "username=admin"},
		"refresh":        {bearerAuth(ref), "grant_type=refresh_token&access_token=" + jwt + "&refresh_token=" + refresh},
	} {
		rec := do(t, h, http.MethodPost, legacy, formAs(c.auth), c.form)
		if rec.Code != http.StatusBadRequest || strings.TrimSpace(rec.Body.String()) != want {
			t.Errorf("%s: %d %s, want 400 %s", name, rec.Code, rec.Body, want)
		}
	}
	if rec := do(t, h, http.MethodPost, legacy, formAs(bearerAuth(jwt)), "username=admin"); rec.Code != http.StatusOK {
		t.Errorf("the same caller's JWT: %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, h, http.MethodPost, "/access/api/v1/tokens", jsonAs(bearerAuth(ref)), `{}`); rec.Code != http.StatusOK {
		t.Errorf("a reference token on the Access route: %d %s", rec.Code, rec.Body)
	}
	// jf config add stores the encrypted password in place of the password,
	// then asks this route for a refreshable token with it: ours is a
	// reference token, but it stands in for 7.x's encrypted password, which
	// 7.x checks as a password.
	enc := do(t, h, http.MethodGet, "/artifactory/api/security/encryptedPassword", basic("admin", "pw"), "")
	mustStatus(t, enc, http.StatusOK, "encrypted password")
	jf := "refreshable=true&scope=member-of-groups:*&username=admin&expires_in=3600"
	if rec := do(t, h, http.MethodPost, legacy, formAs(basic("admin", enc.Body.String())), jf); rec.Code != http.StatusOK {
		t.Errorf("the encrypted password as the Basic password: %d %s", rec.Code, rec.Body)
	}
}

// TestAccRevokeNonRevocable: a token below the revocable threshold that is
// neither refreshable nor forced revocable answers 400 by id and 404 by
// value, "Token not found or not revocable"; a refreshable one of the same
// lifetime is revoked both ways (#406).
func TestAccRevokeNonRevocable(t *testing.T) {
	h := tokenFixture(t, allowBasicTokens)
	admin := basic("admin", "pw")
	short := mintAdmin(t, h, `{"expires_in":600}`)
	id, _ := short["token_id"].(string)
	rec := do(t, h, http.MethodDelete, "/access/api/v1/tokens/"+id, admin, "")
	mustStatus(t, rec, http.StatusBadRequest, "revoke a non-revocable token by id")
	byValue := func(tok any) *httptest.ResponseRecorder {
		raw, _ := tok.(string)
		return do(t, h, http.MethodDelete, "/access/api/v1/tokens/revoke", jsonAs(admin),
			`{"token":"`+raw+`"}`)
	}
	rec = byValue(short["access_token"])
	if rec.Code != http.StatusNotFound ||
		!strings.Contains(rec.Body.String(), "Token not found or not revocable") {
		t.Fatalf("revoke a non-revocable token by value: %d %s", rec.Code, rec.Body)
	}
	shortAccess, _ := short["access_token"].(string)
	rec = do(t, h, http.MethodGet, "/access/api/v1/tokens/me", bearerAuth(shortAccess), "")
	mustStatus(t, rec, http.StatusOK, "a refused revocation leaves the token working")
	first := mintAdmin(t, h, `{"expires_in":600,"refreshable":true}`)
	id, _ = first["token_id"].(string)
	mustStatus(t, do(t, h, http.MethodDelete, "/access/api/v1/tokens/"+id, admin, ""),
		http.StatusOK, "revoke a refreshable token by id")
	second := mintAdmin(t, h, `{"expires_in":600,"refreshable":true}`)
	mustStatus(t, byValue(second["access_token"]), http.StatusOK,
		"revoke a refreshable token by value")
	for _, tok := range []any{first["access_token"], second["access_token"]} {
		raw, _ := tok.(string)
		mustStatus(t, do(t, h, http.MethodGet, "/access/api/v1/tokens/me", bearerAuth(raw), ""),
			http.StatusUnauthorized, "a revoked refreshable token")
	}
}

// withAutoJoin gives the fixture's authenticator the group store, so a
// transient user joins the auto-join groups (readers, which Anything lets
// read every repository) as it does in the running server.
func withAutoJoin(c *Config) {
	a, err := authn.NewAuthenticator(c.Store.Users(), c.Store.Settings(), authn.Options{
		Hash: testHash, Tokens: c.Tokens, Groups: c.Store.Groups(),
	})
	if err != nil {
		panic(err)
	}
	c.Auth = a
}

// TestAccTransientUserToken: a token an administrator mints for a name that is
// no stored user authenticates as a transient user, with what its scope
// gives (JFrog's access-tokens page): a groups scope its groups and
// applied-permissions/admin an administrator. One that carries the user
// scope, as an OIDC exchange issues, acts through the auto-join groups.
// Nothing is stored for the user, so the user API answers 404 for it; its
// tokens are listed and revoked as any other (#406).
func TestAccTransientUserToken(t *testing.T) {
	h, secrets := newTokenFixture(t, allowBasicTokens, withAutoJoin)
	admin := basic("admin", "pw")
	mint := func(body string) string {
		t.Helper()
		tok, _ := mintAdmin(t, h, body)["access_token"].(string)
		return tok
	}
	user := secrets["transient-access"]
	groups := mint(`{"username":"ghost","scope":"applied-permissions/groups:readers"}`)
	spare := mint(`{"username":"ghost","scope":"applied-permissions/groups:readers"}`)
	root := mint(`{"username":"ghost-admin","scope":"applied-permissions/admin"}`)
	const file = "/artifactory/libs-local/fixture/get.txt"
	const users = "/artifactory/api/security/users"
	for name, c := range map[string]struct {
		tok, method, path string
		expected          int
	}{
		"user reads through auto-join":    {user, http.MethodGet, file, http.StatusOK},
		"user deploys nothing":            {user, http.MethodPut, "/artifactory/libs-local/g.txt", http.StatusForbidden},
		"groups reads through its group":  {groups, http.MethodGet, file, http.StatusOK},
		"groups is no administrator":      {groups, http.MethodGet, users, http.StatusForbidden},
		"admin scope is an administrator": {root, http.MethodGet, users, http.StatusOK},
		"admin scope deploys":             {root, http.MethodPut, "/artifactory/libs-local/g.txt", http.StatusCreated},
	} {
		rec := do(t, h, c.method, c.path, bearerAuth(c.tok), "")
		mustStatus(t, rec, c.expected, name)
	}
	// No record: the user API does not know the name, and deleting it
	// revokes nothing.
	mustStatus(t, do(t, h, http.MethodGet, users+"/ghost", admin, ""), http.StatusNotFound,
		"the transient user's record")
	mustStatus(t, do(t, h, http.MethodDelete, users+"/ghost", admin, ""), http.StatusNotFound,
		"deleting the transient user")
	mustStatus(t, do(t, h, http.MethodGet, file, bearerAuth(groups), ""), http.StatusOK,
		"the token after the refused delete")
	// The transient user lists its own tokens and revokes them.
	rec := do(t, h, http.MethodGet, "/access/api/v1/tokens", bearerAuth(user), "")
	if rec.Code != http.StatusOK || strings.Count(rec.Body.String(), "/users/ghost\"") != 2 {
		t.Fatalf("the transient user's tokens: %d %s", rec.Code, rec.Body)
	}
	mustStatus(t, do(t, h, http.MethodDelete, "/access/api/v1/tokens/me", bearerAuth(spare), ""),
		http.StatusOK, "the transient user revokes its token")
	mustStatus(t, do(t, h, http.MethodGet, file, bearerAuth(spare), ""), http.StatusUnauthorized,
		"the revoked transient token")
	// A user of that name created later is who the tokens act as, and
	// deleting that user revokes them with the user's own.
	rec = do(t, h, http.MethodPut, users+"/ghost", jsonAs(admin),
		`{"email":"ghost@example.com","password":"Ghost-pass-1"}`)
	mustStatus(t, rec, http.StatusCreated, "create the user")
	mustStatus(t, do(t, h, http.MethodDelete, users+"/ghost", admin, ""), http.StatusOK,
		"delete the user")
	mustStatus(t, do(t, h, http.MethodGet, file, bearerAuth(groups), ""), http.StatusUnauthorized,
		"the token after its user was deleted")
}

// TestAccTokenNeedsItsUser: a token that acts as its user is refused while
// no user of the name is stored, on both routes, whether an administrator
// names the user or the user's own token asks, and nothing is stored. A
// groups scope needs no user (captured on JFrog 7.184.0).
func TestAccTokenNeedsItsUser(t *testing.T) {
	h, secrets := newTokenFixture(t, allowBasicTokens, withAutoJoin)
	const access = "/access/api/v1/tokens"
	admin := basic("admin", "pw")
	ghost := bearerAuth(secrets["transient-access"])
	list := func() string {
		t.Helper()
		rec := do(t, h, http.MethodGet, access, admin, "")
		mustStatus(t, rec, http.StatusOK, "list the tokens")
		return rec.Body.String()
	}
	before := list()
	const (
		unknown = "User nobody-here does not exist."
		self    = "User ghost does not exist."
		named   = "The user: 'token:ghost' can only create user token(s) for themselves (requested: ghost)"
	)
	for name, c := range map[string]struct {
		path    string
		headers map[string]string
		body    string
		want    string
	}{
		"an administrator, no scope": {access, jsonAs(admin), `{"username":"nobody-here","expires_in":86400}`, unknown},
		"an administrator, the user scope": {
			access, jsonAs(admin), `{"username":"nobody-here","scope":"applied-permissions/user","refreshable":true}`, unknown,
		},
		"an administrator, legacy": {
			legacyTokenPath, formAs(admin), "username=nobody-here&scope=member-of-groups:*&expires_in=86400", unknown,
		},
		"its own token":               {access, jsonAs(ghost), `{}`, self},
		"its own token, user scope":   {access, jsonAs(ghost), `{"scope":"applied-permissions/user"}`, self},
		"its own token, refreshable":  {access, jsonAs(ghost), `{"username":"ghost","refreshable":true}`, self},
		"its own token as a password": {access, jsonAs(basic("ghost", secrets["transient-access"])), `{}`, self},
		"its own token, legacy":       {legacyTokenPath, formAs(ghost), "username=ghost", named},
		"its own token, legacy, a groups scope": {
			legacyTokenPath, formAs(ghost), "username=ghost&scope=member-of-groups:readers", named,
		},
		"its own token, legacy, no name": {legacyTokenPath, formAs(ghost), "scope=api:*", self},
	} {
		rec := do(t, h, http.MethodPost, c.path, c.headers, c.body)
		if want := `{"error":"invalid_request","error_description":"` + c.want + `"}`; rec.Code != http.StatusBadRequest ||
			strings.TrimSpace(rec.Body.String()) != want {
			t.Errorf("%s: %d %s, want 400 %s", name, rec.Code, rec.Body, want)
		}
	}
	for name, body := range map[string]string{
		"for another user": `{"username":"admin"}`,
		"a groups scope":   `{"scope":"applied-permissions/groups:readers"}`,
	} {
		mustStatus(t, do(t, h, http.MethodPost, access, jsonAs(ghost), body), http.StatusForbidden, name)
	}
	if after := list(); after != before {
		t.Fatalf("a refused request stored a token: %s, was %s", after, before)
	}
	groups, _ := mintAdmin(t, h,
		`{"username":"nobody-here","scope":"applied-permissions/groups:readers"}`)["access_token"].(string)
	mustStatus(t, do(t, h, http.MethodGet, "/artifactory/libs-local/fixture/get.txt", bearerAuth(groups), ""),
		http.StatusOK, "a groups scope for a name with no user")
	// A groups scope is narrower than an identity, so its token mints
	// nothing that acts through groups either (decision 0005).
	mustStatus(t, do(t, h, http.MethodPost, access, jsonAs(bearerAuth(groups)),
		`{"scope":"applied-permissions/groups:readers"}`), http.StatusForbidden, "a groups-scoped transient user")
}

// TestAccTransientSelfMint: a token issued before its name was stored mints
// tokens for that user once it is, through the Access route as jf atc does,
// the legacy route as jf rt atc does, and with the token as a Basic
// password. Each new token carries the caller's transient identity and
// scope, and gains nothing: it expires no later than the caller's token,
// and is refreshable only when that token is (#456).
func TestAccTransientSelfMint(t *testing.T) {
	var refreshable string
	h, secrets := newTokenFixture(t, allowBasicTokens, withAutoJoin, func(c *Config) {
		minute := 10 * time.Minute
		issued, err := c.Tokens.Issue(t.Context(), token.Request{
			Username: "ghost", Refreshable: true, ExpiresIn: &minute, ByAdmin: true,
			Identity: kernel.IdentityTransient,
		})
		if err != nil {
			t.Fatal(err)
		}
		refreshable = issued.AccessToken
	})
	storeUser(t, h, "ghost")
	const (
		file   = "/artifactory/libs-local/fixture/get.txt"
		deploy = "/artifactory/libs-local/self-mint.txt"
		access = "/access/api/v1/tokens"
		legacy = "/artifactory/api/security/token"
	)
	caller := secrets["transient-access"]
	for name, c := range map[string]struct {
		path    string
		headers map[string]string
		body    string
	}{
		"access route":       {access, jsonAs(bearerAuth(caller)), `{"expires_in":86400}`},
		"access route, user": {access, jsonAs(bearerAuth(caller)), `{"scope":"applied-permissions/user"}`},
		"legacy route":       {legacy, formAs(bearerAuth(caller)), "username=ghost&expires_in=86400"},
		"token as password":  {access, jsonAs(basic("ghost", caller)), `{}`},
		// 0 means the default lifetime, which the caller's own token caps.
		"never expiring": {access, jsonAs(bearerAuth(caller)), `{"expires_in":0}`},
	} {
		rec := do(t, h, http.MethodPost, c.path, c.headers, c.body)
		mustStatus(t, rec, http.StatusOK, name)
		out := decodeObject(t, rec.Body.String())
		tok, _ := out["access_token"].(string)
		if left, _ := out["expires_in"].(float64); out["scope"] != "applied-permissions/user" ||
			left < 1 || left > 3600 {
			t.Fatalf("%s: %s", name, rec.Body)
		}
		mustStatus(t, do(t, h, http.MethodGet, file, bearerAuth(tok), ""), http.StatusOK,
			name+": reads through the auto-join group, as the caller does")
		mustStatus(t, do(t, h, http.MethodPut, deploy, bearerAuth(tok), "x"),
			http.StatusForbidden, name+": deploys nothing, as the caller does not")
		mustStatus(t, do(t, h, http.MethodGet, "/access/api/v1/tokens/me", bearerAuth(tok), ""),
			http.StatusOK, name+": reads its own record")
	}
	for name, body := range map[string]string{
		"refreshable from a token that is not": `{"refreshable":true}`,
		"for another user":                     `{"username":"admin"}`,
		"another scope":                        `{"scope":"applied-permissions/groups:readers"}`,
	} {
		mustStatus(t, do(t, h, http.MethodPost, access, jsonAs(bearerAuth(caller)), body),
			http.StatusForbidden, name)
	}

	// A refreshable caller may mint a refreshable token, which refreshes as
	// the same user.
	rec := do(
		t,
		h,
		http.MethodPost,
		access,
		jsonAs(bearerAuth(refreshable)),
		`{"refreshable":true}`,
	)
	mustStatus(t, rec, http.StatusOK, "refreshable from a refreshable token")
	minted := decodeObject(t, rec.Body.String())
	refresh, _ := minted["refresh_token"].(string)
	replaced, _ := minted["access_token"].(string)
	rec = do(t, h, http.MethodPost, access, jsonAs(bearerAuth(replaced)),
		`{"grant_type":"refresh_token","refresh_token":"`+refresh+`"}`)
	mustStatus(t, rec, http.StatusOK, "refresh the user's token")
	next, _ := decodeObject(t, rec.Body.String())["access_token"].(string)
	mustStatus(t, do(t, h, http.MethodGet, file, bearerAuth(next), ""), http.StatusOK,
		"the refreshed token")
}

// TestAccDefaultExpiryApplies: the default set through the API is what a token
// created without expires_in gets.
func TestAccDefaultExpiryApplies(t *testing.T) {
	h := tokenFixture(t, allowBasicTokens)
	rec := do(
		t,
		h,
		http.MethodGet,
		"/access/api/v1/config/token/default_expiry",
		basic("admin", "pw"),
		"",
	)
	// One year while no administrator has set it, token.default-expiry's
	// default (#406).
	if decodeObject(t, rec.Body.String())["default_token_expiration"] != float64(31536000) {
		t.Fatalf("default: %s", rec.Body)
	}
	if got := mintAdmin(t, h, `{}`)["expires_in"]; got != float64(31536000) {
		t.Fatalf("expires_in %v, want a year", got)
	}
	if rec := do(
		t,
		h,
		http.MethodPut,
		"/access/api/v1/config/token/default_expiry",
		jsonAs(
			basic("admin", "pw"),
		),
		`{"default_token_expiration":7200}`,
	); rec.Code != http.StatusOK {
		t.Fatalf("set: %d %s", rec.Code, rec.Body)
	}
	if got := mintAdmin(t, h, `{}`)["expires_in"]; got != float64(7200) {
		t.Fatalf("expires_in %v, want the new default", got)
	}
	// The legacy route keeps its own default, whatever the Access one is:
	// a year, 7.161.26's access.token.expiresIn.default, which a
	// non-administrator may have too.
	for _, who := range []string{"admin", "user"} {
		rec = do(t, h, http.MethodPost, "/artifactory/api/security/token",
			formAs(basic(who, "pw")), "username="+who)
		if got := decodeObject(t, rec.Body.String())["expires_in"]; rec.Code != http.StatusOK ||
			got != float64(31536000) {
			t.Fatalf("%s's legacy default: %d %s", who, rec.Code, rec.Body)
		}
	}
}

// TestAccUserZeroExpiryIsTheDefault: on the Access route expires_in 0 from
// anyone but an administrator is the default lifetime, as captured on JFrog
// 7.184.0 with the default of one year; that it follows a changed default is
// [I]. It gives what the same request without the field gives and never more,
// so while the default is itself 0 both are refused. An administrator's 0
// still means never, and the legacy route still refuses a user's.
func TestAccUserZeroExpiryIsTheDefault(t *testing.T) {
	h := tokenFixture(t, allowBasicTokens)
	const access = "/access/api/v1/tokens"
	user := basic("user", "pw")
	for _, c := range []struct {
		name       string
		set, want  float64
		wantStatus int
	}{
		{"one year", 31536000, 31536000, http.StatusOK},
		{"two hours", 7200, 7200, http.StatusOK},
		{"never", 0, 0, http.StatusForbidden},
	} {
		mustStatus(t, do(t, h, http.MethodPut, "/access/api/v1/config/token/default_expiry",
			jsonAs(basic("admin", "pw")), fmt.Sprintf(`{"default_token_expiration":%.0f}`, c.set)),
			http.StatusOK, "set the default to "+c.name)
		for _, body := range []string{`{"expires_in":0}`, `{}`, `{"expires_in":0,"refreshable":true}`} {
			rec := do(t, h, http.MethodPost, access, jsonAs(user), body)
			mustStatus(t, rec, c.wantStatus, "a user's "+body+", default "+c.name)
			if c.wantStatus != http.StatusOK {
				continue
			}
			if got := decodeObject(t, rec.Body.String())["expires_in"]; got != c.want {
				t.Errorf("a user's %s, default %s: expires_in %v, want %v", body, c.name, got, c.want)
			}
		}
		if got := mintAdmin(t, h, `{"expires_in":0}`)["expires_in"]; got != float64(0) {
			t.Errorf("an administrator's 0, default %s: expires_in %v", c.name, got)
		}
		// 0 changes the lifetime alone: what else a user may not ask for
		// stays refused.
		for _, body := range []string{
			`{"expires_in":0,"username":"admin"}`,
			`{"expires_in":0,"scope":"applied-permissions/admin"}`,
			`{"expires_in":0,"scope":"applied-permissions/groups:readers"}`,
		} {
			mustStatus(t, do(t, h, http.MethodPost, access, jsonAs(user), body), http.StatusForbidden, body)
		}
		mustStatus(t, do(t, h, http.MethodPost, legacyTokenPath, formAs(user), "expires_in=0"),
			http.StatusBadRequest, "a user's legacy token for 0 s")
	}
}

// TestAccLegacyTokenRefreshAndEncryptedPassword: the legacy form refreshes with
// the pair of tokens alone; the encrypted password is a reference token that
// works as a credential, and a token caller cannot obtain one.
func TestAccLegacyTokenRefreshAndEncryptedPassword(t *testing.T) {
	h := tokenFixture(t)
	rec := do(
		t,
		h,
		http.MethodPost,
		"/artifactory/api/security/token",
		formAs(basic("admin", "pw")),
		"refreshable=true&expires_in=86400&scope=api:*",
	)
	created := decodeObject(t, rec.Body.String())
	if rec.Code != http.StatusOK || created["scope"] != "applied-permissions/user" {
		t.Fatalf("legacy create: %d %s", rec.Code, rec.Body)
	}
	rec = do(t, h, http.MethodPost, "/artifactory/api/security/token", formAs(nil), url.Values{
		"grant_type": {
			"refresh_token",
		},
		"refresh_token": {created["refresh_token"].(string)}, //nolint:forcetypeassert // fixture
		"access_token":  {created["access_token"].(string)},  //nolint:forcetypeassert // fixture
	}.Encode())
	if rec.Code != http.StatusOK {
		t.Fatalf("legacy refresh: %d %s", rec.Code, rec.Body)
	}
	// The refresh revoked the first token; the new one is the token caller
	// below.
	refreshed := decodeObject(t, rec.Body.String())
	rec = do(
		t,
		h,
		http.MethodGet,
		"/artifactory/api/security/encryptedPassword",
		basic("admin", "pw"),
		"",
	)
	ref := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.HasPrefix(ref, "cmVmd") {
		t.Fatalf("encrypted password: %d %s", rec.Code, ref)
	}
	if rec := do(t, h, http.MethodGet, "/artifactory/api/system/license",
		map[string]string{"X-JFrog-Art-Api": ref}, ""); rec.Code != http.StatusOK {
		t.Fatalf("the encrypted password as a credential: %d", rec.Code)
	}
	if rec := do(
		t,
		h,
		http.MethodGet,
		"/artifactory/api/security/encryptedPassword",
		bearerAuth(
			refreshed["access_token"].(string),
		),
		"",
	); rec.Code != http.StatusBadRequest { //nolint:forcetypeassert // fixture
		t.Fatalf("encrypted password for a token caller: %d", rec.Code)
	}
}

// TestAccTokenAPIWithoutService: a router built without a token service answers
// the token API 501, as for an operation not built.
func TestAccTokenAPIWithoutService(t *testing.T) {
	h, secrets := newTokenFixture(t, func(c *Config) { c.Tokens = nil })
	for _, r := range []struct{ method, path, body string }{
		{http.MethodPost, "/access/api/v1/tokens", `{}`},
		{http.MethodGet, "/access/api/v1/tokens", ""},
		{http.MethodGet, "/access/api/v1/tokens/x", ""},
		{http.MethodDelete, "/access/api/v1/tokens/revoke", `{"token":"x"}`},
		{http.MethodGet, "/artifactory/api/security/token", ""},
		{http.MethodPost, "/artifactory/api/security/token/revoke", ""},
		{http.MethodGet, "/artifactory/api/security/encryptedPassword", ""},
	} {
		creds := basic("admin", "pw")
		if strings.HasPrefix(r.path, "/access/") {
			creds = bearerAuth(secrets["short-access"])
		}
		if rec := do(t, h, r.method, r.path, jsonAs(creds), r.body); rec.Code != http.StatusNotImplemented {
			t.Errorf("%s %s: %d, want 501", r.method, r.path, rec.Code)
		}
	}
}

// TestAccRefreshWithExpiredAccessToken is the JFrog CLI's refresh: the expired
// access token as the Bearer credential and its refresh token in the body.
// The new token works; the expired one refreshes once and no other route
// accepts it.
func TestAccRefreshWithExpiredAccessToken(t *testing.T) {
	h, secrets := newTokenFixture(t)
	if rec := do(
		t,
		h,
		http.MethodGet,
		"/access/api/v1/tokens",
		bearerAuth(secrets["expired-access"]),
		"",
	); rec.Code != http.StatusUnauthorized {
		t.Fatalf("an expired token on another route: %d", rec.Code)
	}
	refresh := `{"grant_type":"refresh_token","refresh_token":"` + secrets["expired-refresh"] + `"}`
	rec := do(
		t,
		h,
		http.MethodPost,
		"/access/api/v1/tokens",
		jsonAs(bearerAuth(secrets["expired-access"])),
		refresh,
	)
	if rec.Code != http.StatusOK {
		t.Fatalf("refresh with the expired token: %d %s", rec.Code, rec.Body)
	}
	next := decodeObject(t, rec.Body.String())
	access, _ := next["access_token"].(string)
	if rec := do(
		t,
		h,
		http.MethodGet,
		"/access/api/v1/tokens/me",
		bearerAuth(access),
		"",
	); rec.Code != http.StatusOK ||
		next["expires_in"] != float64(3600) ||
		next["refresh_token"] == "" {
		t.Fatalf("the refreshed token: %d %v", rec.Code, next)
	}
	if rec := do(
		t,
		h,
		http.MethodPost,
		"/access/api/v1/tokens",
		jsonAs(bearerAuth(secrets["expired-access"])),
		refresh,
	); rec.Code != http.StatusUnauthorized {
		t.Fatalf("a second refresh with the replaced token: %d", rec.Code)
	}
}

// TestAccEncryptedPasswordFollowsThePassword: the encrypted password is the
// same on every request, stands for the password until it is set or
// expired, and is then replaced by a new value.
func TestAccEncryptedPasswordFollowsThePassword(t *testing.T) {
	h := tokenFixture(t)
	const encPath = "/artifactory/api/security/encryptedPassword"
	get := func(password string) string {
		t.Helper()
		rec := do(t, h, http.MethodGet, encPath, basic("user", password), "")
		if rec.Code != http.StatusOK {
			t.Fatalf("encrypted password: %d %s", rec.Code, rec.Body)
		}
		return rec.Body.String()
	}
	// works answers what the encrypted password gets as a Basic password.
	// As an X-JFrog-Art-Api key it gets the same, but that a refused key
	// answers 403 where the refused password answers 401, as 7.x's entry
	// point answers them (isAlreadyAuthedApiKeyRequest, #1464).
	works := func(enc string) int {
		t.Helper()
		art := do(
			t,
			h,
			http.MethodGet,
			"/artifactory/api/repositories",
			map[string]string{"X-JFrog-Art-Api": enc},
			"",
		)
		pw := do(
			t,
			h,
			http.MethodGet,
			"/artifactory/api/repositories",
			basic("user", enc),
			"",
		)
		want := pw.Code
		if want == http.StatusUnauthorized {
			want = http.StatusForbidden
		}
		if art.Code != want {
			t.Fatalf("as X-JFrog-Art-Api %d, as a Basic password %d", art.Code, pw.Code)
		}
		return pw.Code
	}
	admin := func(method, path, body string) {
		t.Helper()
		if rec := do(
			t,
			h,
			method,
			path,
			jsonAs(basic("admin", "pw")),
			body,
		); rec.Code != http.StatusOK {
			t.Fatalf("%s %s: %d %s", method, path, rec.Code, rec.Body)
		}
	}

	first := get("pw")
	if again := get("pw"); again != first || works(first) != http.StatusOK {
		t.Fatalf("a repeat request: %q, want %q", again, first)
	}
	admin(http.MethodPost, secUsers+"/user", `{"password":"New-pass1"}`)
	if code := works(first); code != http.StatusUnauthorized {
		t.Fatalf("the encrypted password of the old password: %d", code)
	}
	second := get("New-pass1")
	if second == first || works(second) != http.StatusOK {
		t.Fatalf("after a password change: %q", second)
	}
	enforceExpiry(t, h)
	admin(http.MethodPost, secExpire, `["user"]`)
	if code := works(second); code != http.StatusUnauthorized {
		t.Fatalf("the encrypted password of an expired password: %d", code)
	}
	admin(http.MethodPost, secUnexpire+"user", "")
	if third := get("New-pass1"); third == second || works(third) != http.StatusOK {
		t.Fatalf("after the expiry was lifted: %q", third)
	}
}

// TestAccLegacyRefreshWithoutAuthenticator: with no authenticator nothing can
// verify the form's access_token, so a legacy refresh is refused.
func TestAccLegacyRefreshWithoutAuthenticator(t *testing.T) {
	h, secrets := newTokenFixture(t, func(c *Config) { c.Auth = nil })
	body := strings.TrimPrefix(
		lRefresh(secrets["legacy-access"], secrets["legacy-refresh"]),
		"form:",
	)
	if rec := do(
		t,
		h,
		http.MethodPost,
		legacyTokenPath,
		formAs(nil),
		body,
	); rec.Code != http.StatusUnauthorized {
		t.Fatalf("legacy refresh without an authenticator: %d %s", rec.Code, rec.Body)
	}
}

// The JFrog CLI swaps a configured user's password for a legacy token
// scoped member-of-groups:*. Artifactory gives such a token the real user's
// identity, so an administrator's token administers; named groups stay
// groups only.
func TestAccLegacyMemberOfAllGroupsIsTheUser(t *testing.T) {
	h := tokenFixture(t)
	tokenFor := func(scope string) string {
		t.Helper()
		rec := do(
			t,
			h,
			http.MethodPost,
			"/artifactory/api/security/token",
			formAs(
				basic("admin", "pw"),
			),
			"username=admin&refreshable=true&scope="+url.QueryEscape(scope),
		)
		created := decodeObject(t, rec.Body.String())
		tok, _ := created["access_token"].(string)
		if rec.Code != http.StatusOK || tok == "" {
			t.Fatalf("create %s: %d %s", scope, rec.Code, rec.Body)
		}
		return tok
	}
	create := func(tok, key string) int {
		return do(t, h, http.MethodPut, "/artifactory/api/repositories/"+key,
			jsonAs(bearerAuth(tok)), `{"rclass":"local","packageType":"generic"}`).Code
	}
	if code := create(tokenFor("member-of-groups:*"), "by-all-groups"); code != http.StatusOK {
		t.Fatalf("member-of-groups:* for an administrator: %d, want 200", code)
	}
	if code := create(
		tokenFor("member-of-groups:readers"),
		"by-readers",
	); code != http.StatusForbidden {
		t.Fatalf("member-of-groups:readers for an administrator: %d, want 403", code)
	}
}

// TestAccTokenListScopeFilter: the scope parameter (Artifactory 7.133.3) keeps
// the tokens whose whole scope, or one of its space-separated scopes, is the
// string; a scope no token has lists nothing, and no parameter lists every
// token. A token issued with a reference token is listed like any other.
func TestAccTokenListScopeFilter(t *testing.T) {
	h := tokenFixture(t, allowBasicTokens)
	mint := func(body string) string {
		t.Helper()
		id, _ := mintAdmin(t, h, body)["token_id"].(string)
		return id
	}
	group := mint(`{"scope":"applied-permissions/groups:readers","expires_in":86400}`)
	both := mint(
		`{"scope":"applied-permissions/groups:readers system:metrics:r","expires_in":86400}`,
	)
	storeUser(t, h, "svc")
	user := mint(`{"username":"svc","scope":"applied-permissions/user","expires_in":86400,` +
		`"include_reference_token":true}`)
	list := func(scope string) []string {
		t.Helper()
		path := "/access/api/v1/tokens"
		if scope != "" {
			path += "?scope=" + url.QueryEscape(scope)
		}
		rec := do(t, h, http.MethodGet, path, basic("admin", "pw"), "")
		var page struct {
			Tokens []struct {
				ID string `json:"token_id"`
			} `json:"tokens"`
		}
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &page) != nil {
			t.Fatalf("list %q: %d %s", scope, rec.Code, rec.Body)
		}
		ids := make([]string, 0, len(page.Tokens))
		for _, tk := range page.Tokens {
			ids = append(ids, tk.ID)
		}
		return ids
	}
	has := func(ids []string, want ...string) bool {
		for _, w := range want {
			if !slices.Contains(ids, w) {
				return false
			}
		}
		return true
	}
	if got := list("applied-permissions/groups:readers"); len(got) != 2 || !has(got, group, both) {
		t.Errorf("group scope: %v", got)
	}
	if got := list("applied-permissions/groups:readers system:metrics:r"); len(got) != 1 ||
		!has(got, both) {
		t.Errorf("whole scope: %v", got)
	}
	users := list("applied-permissions/user")
	if !has(users, user) || has(users, group) || has(users, both) {
		t.Errorf("user scope: %v", users)
	}
	if got := list("applied-permissions/groups:writers"); len(got) != 0 {
		t.Errorf("unknown scope: %v", got)
	}
	if got := list(""); !has(got, group, both, user) {
		t.Errorf("no filter: %v", got)
	}
}
