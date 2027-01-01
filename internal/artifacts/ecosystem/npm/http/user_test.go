package npmhttp_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	npmhttp "github.com/weaveplatform/artifactweave/internal/artifacts/ecosystem/npm/http"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/instance"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
)

// accounts is the npm fixture with login and logout served by a real
// authenticator and token service, over users whose password is "pw":
//   - ann, enabled;
//   - locked, whose account is locked;
//   - expired, whose password an administrator expired;
//   - external, whose internal password is disabled;
//   - off, a disabled user.
type accounts struct {
	*fixture
	kit *accesstest.Kit
}

// newAccounts builds the fixture; settings are stored first, so the
// authenticator reads them on its first login.
func newAccounts(t *testing.T, settings map[string]any, expiry time.Duration) *accounts {
	t.Helper()
	ctx := context.Background()
	f := newFixture(t)
	for k, v := range settings {
		if err := f.db.Settings().Put(ctx, k, v); err != nil {
			t.Fatal(err)
		}
	}
	hash := accesstest.HashPassword(t, "pw")
	for _, u := range []accesstest.User{
		{Name: "ann", PasswordHash: hash},
		{Name: "locked", PasswordHash: hash, Status: accesstest.UserLocked},
		{Name: "expired", PasswordHash: hash, PasswordExpired: true},
		{Name: "external", PasswordHash: hash, InternalPasswordDisabled: true},
		{Name: "off", PasswordHash: hash, Status: accesstest.UserDisabled},
	} {
		if err := f.db.Users().Create(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.db.Instance().Init(ctx, instance.InstanceIdentity{
		InstanceID: "jfrt@01234567-89ab-4cde-8f01-23456789abcd", ProtocolVersion: 1,
	}); err != nil {
		t.Fatal(err)
	}
	// Login and logout reach the authenticator and the service through the
	// access module's bindings, as the server wires them from app's module.
	kit := accesstest.Over(t, f.db, accesstest.WithTokens())
	f.remount(t, npmhttp.Options{Accounts: npmhttp.Accounts{
		Passwords: kit.API().Authenticator, Tokens: kit.API().Tokens, TokenExpiry: expiry,
	}})
	return &accounts{fixture: f, kit: kit}
}

const loginPath = registry + "-/user/org.couchdb.user:"

// login sends npm-profile's loginCouch body for name with password.
func (f *accounts) login(name, password string) *httptest.ResponseRecorder {
	body := `{"_id":"org.couchdb.user:` + name + `","name":"` + name + `","password":"` +
		password + `","type":"user","roles":[],"date":"2026-10-19T09:00:00.000Z"}`
	return f.send("PUT", loginPath+name, "", strings.NewReader(body))
}

// encryptedPassword is name's encrypted password, asked with the password.
func (f *accounts) encryptedPassword(t *testing.T, name string) string {
	t.Helper()
	p, err := f.kit.API().Authenticator.Basic(t.Context(), name, "pw")
	if err != nil {
		t.Fatal(err)
	}
	secret, err := f.kit.API().Tokens.EncryptedPassword(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	return secret
}

// tokenOf is the token a successful login answered.
func tokenOf(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	wantStatus(t, rec, http.StatusCreated)
	tok, _ := decode(t, rec)["token"].(string)
	if tok == "" {
		t.Fatalf("no token: %s", rec.Body)
	}
	return tok
}

// A legacy login answers 201 with an access token that authenticates as
// the user with the user's own permissions, lasts npm.login_token_expiry,
// and can be revoked whatever its lifetime.
func TestAccLogin(t *testing.T) {
	for _, c := range []struct {
		expiry, expected time.Duration
	}{
		{0, npmhttp.DefaultLoginTokenExpiry},
		{time.Hour, time.Hour},
	} {
		f := newAccounts(t, nil, c.expiry)
		rec := f.login("ann", "pw")
		got := decode(t, rec)
		tok := tokenOf(t, rec)
		if got["ok"] != true || got["id"] != "org.couchdb.user:ann" {
			t.Errorf("answer %s", rec.Body)
		}
		rec2, err := f.kit.Verify(context.Background(), tok)
		if err != nil {
			t.Fatal(err)
		}
		if !rec2.Revocable || rec2.Description != "npm login" ||
			rec2.Scope.String() != kernel.UserScope().String() ||
			rec2.ExpiresAt.Sub(rec2.IssuedAt) != c.expected {
			t.Errorf("expiry %s: token %+v", c.expiry, rec2)
		}
		p, err := f.kit.API().Authenticator.Token(context.Background(), tok, "")
		if err != nil || p.Name != "ann" || p.Admin {
			t.Errorf("token authenticates as %+v, %v", p, err)
		}
	}
}

// The user is the one the path names, encoded as npm-profile encodes it;
// the body must name the same user.
func TestAccLoginNames(t *testing.T) {
	f := newAccounts(t, nil, 0)
	ctx := context.Background()
	hash := accesstest.HashPassword(t, "pw")
	if err := f.db.Users().
		Create(ctx, accesstest.User{Name: "a@b.example", PasswordHash: hash}); err != nil {
		t.Fatal(err)
	}
	body := `{"name":"a@b.example","password":"pw"}`
	rec := f.send("PUT", loginPath+"a%40b.example", "", strings.NewReader(body))
	tokenOf(t, rec)
	for _, c := range []struct{ path, body string }{
		{loginPath + "ann", `{"name":"bob","password":"pw"}`},
		{loginPath + "ann", `{"password":"pw"}`},
		{loginPath + "ann", `{"name":"ann","password":`},
		{loginPath + "ann", `["ann"]`},
	} {
		rec := f.send("PUT", c.path, "", strings.NewReader(c.body))
		wantStatus(t, rec, http.StatusBadRequest)
		if decode(t, rec)["error"] == nil {
			t.Errorf("%s %s: not npm's envelope: %s", c.path, c.body, rec.Body)
		}
	}
	// A path naming no user is no login route.
	wantStatus(t, f.send("PUT", loginPath, "", strings.NewReader(`{"name":""}`)),
		http.StatusMethodNotAllowed)
	big := `{"name":"ann","password":"` + strings.Repeat("x", 64<<10) + `"}`
	wantStatus(t, f.send("PUT", loginPath+"ann", "", strings.NewReader(big)),
		http.StatusRequestEntityTooLarge)
}

// A login's password meets every check a Basic login's does, with the
// same answers: never 400 or 409, which npm reads as "no such user" and
// "update the user".
func TestAccLoginRefusals(t *testing.T) {
	f := newAccounts(t, nil, 0)
	for _, c := range []struct {
		name, password string
		expected       int
		msg            string
	}{
		{"ann", "wrong", http.StatusUnauthorized, "Bad Credentials"},
		{"nobody-here", "pw", http.StatusUnauthorized, "Bad Credentials"},
		{"ann", "", http.StatusUnauthorized, "Bad Credentials"},
		{"locked", "pw", http.StatusForbidden, "Login has failed. Due to Incorrect username/password or locked user."},
		{"expired", "pw", http.StatusForbidden, "Password has expired"},
		{"external", "pw", http.StatusUnauthorized, "Bad Credentials"},
		{"off", "pw", http.StatusUnauthorized, "Bad Credentials"},
	} {
		wantError(t, f.login(c.name, c.password), c.expected, c.msg)
	}
	issued, _, err := f.db.Tokens().
		List(context.Background(), accesstest.TokenFilter{}, kernel.Page{})
	if err != nil || len(issued) != 0 {
		t.Errorf("refused logins issued tokens: %v, %v", issued, err)
	}
}

// An npm login goes through the Basic login rules: with internal password
// login switched off and no external login provider enabled, the login
// switches it back on and succeeds, as 7.161.26's
// SecurityUtils.forceEnableBasicAuthIfNeeded does (#2495). The refusal
// while a directory is enabled is the authenticator's own test
// (TestUnitInternalPasswordSwitchSparesDirectories).
func TestAccLoginBasicAuthDisabled(t *testing.T) {
	f := newAccounts(t, map[string]any{settings.SettingBasicAuthEnabled: false}, 0)
	if rec := f.login("ann", "pw"); rec.Code != http.StatusCreated {
		t.Fatalf("login with no provider enabled: %d %s", rec.Code, rec.Body)
	}
	on := false
	if err := f.db.Settings().Get(t.Context(), settings.SettingBasicAuthEnabled, &on); err != nil || !on {
		t.Fatalf("internal password login after the login: %v %v", on, err)
	}
}

// token.allow_basic_auth governs the Access token API alone; the server
// gives the npm handlers no say in it, so a login succeeds whatever it is.
// Failed logins count toward the user lock as Basic ones do.
func TestAccLoginCountsFailures(t *testing.T) {
	f := newAccounts(t, map[string]any{
		settings.SettingUserLockPolicy: accesstest.UserLockPolicy{
			Enabled:       true,
			LoginAttempts: 2,
		},
		settings.SettingAccessLockSettings: accesstest.AccessLockSettings{},
	}, 0)
	for range 2 {
		wantError(t, f.login("ann", "wrong"), http.StatusUnauthorized, "Bad Credentials")
	}
	wantError(
		t,
		f.login("ann", "pw"),
		http.StatusForbidden,
		"Login has failed. Due to Incorrect username/password or locked user.",
	)
	if _, err := f.kit.API().Authenticator.Basic(
		context.Background(),
		"ann",
		"pw",
	); !errors.Is(
		err,
		kernel.ErrAccountLocked,
	) {
		t.Errorf("Basic after the failed logins: %v", err)
	}
}

// Failed logins suspend the name as failed Basic logins do, and while the
// suspension lasts even the right password is refused.
func TestAccLoginSuspension(t *testing.T) {
	f := newAccounts(t, map[string]any{
		settings.SettingAccessLockSettings: accesstest.AccessLockSettings{
			ClientLoginSuspensionEnabled: true, MaxLoginDelayIncorrectAttempts: 1,
			BaseLoginDelayMillis: 60_000, MaxLoginDelayMillis: 60_000,
		},
	}, 0)
	wantError(t, f.login("ann", "wrong"), http.StatusUnauthorized, "Bad Credentials")
	wantError(t, f.login("ann", "pw"), http.StatusForbidden, "recurrent login failures")
	_, err := f.kit.API().Authenticator.Basic(context.Background(), "ann", "pw")
	if !errors.Is(err, accesstest.ErrLoginSuspended) {
		t.Errorf("Basic during the suspension: %v", err)
	}
}

// A token sent as the password logs in as the stored user it acts as, as a
// Basic password that is a token does. A token narrower than its user, a
// registry token or a transient user's would gain a broader credential, and
// is refused as wrong credentials.
func TestAccLoginWithToken(t *testing.T) {
	f := newAccounts(t, nil, 0)
	ctx := context.Background()
	hour := time.Hour
	issue := func(user, scope string, id kernel.TokenIdentity) accessapi.IssuedToken {
		t.Helper()
		s, err := kernel.ParseScope(scope)
		if err != nil {
			t.Fatal(err)
		}
		issued, err := f.kit.API().Tokens.Issue(ctx, accessapi.TokenRequest{
			Username: user, Scope: s, ExpiresIn: &hour, ByAdmin: true, Identity: id,
		})
		if err != nil {
			t.Fatal(err)
		}
		return issued
	}
	whole := issue("ann", "applied-permissions/user", kernel.IdentityStored)
	tokenOf(t, f.login("ann", whole.AccessToken))
	encrypted := f.encryptedPassword(t, "ann")
	tokenOf(t, f.login("ann", encrypted))
	registryToken, err := f.kit.API().Tokens.IssueRegistry(ctx, accessapi.RegistryTokenRequest{
		Username: "ann", ExpiresIn: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string]string{
		"narrowed":  issue("ann", "applied-permissions/groups:readers", kernel.IdentityStored).AccessToken,
		"registry":  registryToken.AccessToken,
		"transient": issue("ghost", "applied-permissions/user", kernel.IdentityTransient).AccessToken,
		"other":     whole.AccessToken,
	} {
		user := "ann"
		if name == "transient" {
			user = "ghost"
		}
		if name == "other" {
			user = "locked"
		}
		wantError(t, f.login(user, raw), http.StatusUnauthorized, "Bad Credentials")
	}
}

// Without an authenticator or a token service there is nothing to log in
// with: 501.
func TestAccLoginNotServed(t *testing.T) {
	f := newFixture(t)
	rec := f.send("PUT", loginPath+"ann", "", strings.NewReader(`{"name":"ann","password":"pw"}`))
	wantStatus(t, rec, http.StatusNotImplemented)
	// Logout has nothing to revoke, and still lets npm forget its token.
	wantStatus(t, f.do("DELETE", registry+"-/user/token/abc", ""), http.StatusOK)
}

// A token service that fails to issue is a fault.
func TestAccLoginIssueFailure(t *testing.T) {
	f := newAccounts(t, nil, 0)
	f.remount(t, npmhttp.Options{Accounts: npmhttp.Accounts{
		Passwords: f.kit.API().Authenticator, Tokens: failingTokens{},
	}})
	wantStatus(t, f.login("ann", "pw"), http.StatusInternalServerError)
	if len(f.faults) != 1 || !errors.Is(f.faults[0], errTokens) {
		t.Errorf("faults %v", f.faults)
	}
}

// Logout revokes the token its path names: the token npm logged in with
// stops authenticating at once. It answers 200 whatever it finds, so npm
// forgets a token that is already gone too.
func TestAccLogout(t *testing.T) {
	f := newAccounts(t, nil, 0)
	ctx := context.Background()
	authn := f.kit.API().Authenticator
	tok := tokenOf(t, f.login("ann", "pw"))
	rec := f.do("DELETE", registry+"-/user/token/"+tok, "")
	wantStatus(t, rec, http.StatusOK)
	if decode(t, rec)["ok"] != true {
		t.Errorf("answer %s", rec.Body)
	}
	if _, err := authn.Token(ctx, tok, ""); !errors.Is(err, kernel.ErrBadCredentials) {
		t.Errorf("token after logout: %v", err)
	}
	// Gone already, never a token, and a reference token.
	wantStatus(t, f.do("DELETE", registry+"-/user/token/"+tok, ""), http.StatusOK)
	wantStatus(t, f.do("DELETE", registry+"-/user/token/not-a-token", ""), http.StatusOK)
	ref := f.encryptedPassword(t, "ann")
	wantStatus(t, f.do("DELETE", registry+"-/user/token/"+ref, ""), http.StatusOK)
	if _, err := authn.Token(ctx, ref, "ann"); !errors.Is(err, kernel.ErrBadCredentials) {
		t.Errorf("reference token after logout: %v", err)
	}
}

// A token that cannot be revoked, shorter than the revocable threshold
// and neither forced revocable nor refreshable, stays until it expires; a
// login's token is always revocable, so this is never one npm logged in
// with.
func TestAccLogoutOfIrrevocableToken(t *testing.T) {
	f := newAccounts(t, nil, 0)
	ctx := context.Background()
	hour := time.Hour
	issued, err := f.kit.API().Tokens.Issue(
		ctx,
		accessapi.TokenRequest{Username: "ann", ExpiresIn: &hour},
	)
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, f.do("DELETE", registry+"-/user/token/"+issued.AccessToken, ""), http.StatusOK)
	if _, err := f.kit.API().Authenticator.Token(ctx, issued.AccessToken, ""); err != nil {
		t.Errorf("irrevocable token after logout: %v", err)
	}
}

// A store that fails to revoke is a fault, not a logout.
func TestAccLogoutFailure(t *testing.T) {
	f := newFixture(t)
	f.remount(t, npmhttp.Options{Accounts: npmhttp.Accounts{Tokens: failingTokens{}}})
	wantStatus(t, f.do("DELETE", registry+"-/user/token/abc", ""), http.StatusInternalServerError)
	if len(f.faults) != 1 || !errors.Is(f.faults[0], errTokens) {
		t.Errorf("faults %v", f.faults)
	}
}

var errTokens = errors.New("token store down")

// failingTokens is a token service whose store is down.
type failingTokens struct{}

func (failingTokens) Issue(context.Context, accessapi.TokenRequest) (accessapi.IssuedToken, error) {
	return accessapi.IssuedToken{}, errTokens
}

func (failingTokens) RevokeValue(context.Context, string) error { return errTokens }
