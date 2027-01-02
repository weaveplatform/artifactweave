package access_test

// This file holds the tests of the Authorization values 7.x reads no
// credential from (#1451): "Basic Og==", a blank Basic value, the Basic
// scheme spelled other than exactly "Basic ", a Bearer value without a
// token, any other scheme, and a blank X-JFrog-Art-Api. 7.161.26's
// RequestUtils.getBasicAuthorization admits only "Basic " followed by a
// value neither blank nor "Og==". Bearer is read by the props filter as
// "Bearer " exactly in a value of nine units or more
// (AuthenticationFilterUtils.getOauthTokenKeyValue), and by
// getBearerAuthenticationValue as "bearer " in any case followed by a value
// that is not blank. No open source filter reads another scheme, and
// getApiKeyTokenKeyValue skips a blank X-JFrog-Art-Api.
// So AccessFilter.useAnonymousIfPossible serves them as a request without
// credentials: anonymous while anonymous access is on, the entry point's
// "Authentication is required" while it is off. JFrog meant it so for
// "Og==" (RTFACT-6765, 3.4.0). The Basic filter also declines the
// anonymous user name while anonymous access is off
// (ArtifactoryBasicAuthenticationFilter.acceptFilter), and JFrog 7.184.0
// serves that name as anonymous while it is on, as captured (#2880). Whether
// a commercial filter reads any of the others is not public [I].

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/access/core/token"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
	"github.com/weaveplatform/artifactweave/test/server/support"
)

// The file anonymous may read while anonymous access is on and "user" may
// not read at all, and the routes the tests call beside it.
const (
	ignoredFile    = "/artifactory/libs-local/ignored/a.txt"
	ignoredContent = "hello"
	ignoredPing    = "/artifactory/api/system/ping"
	ignoredAPIKey  = "/artifactory/api/security/apiKey"
)

// encoded is base64 of user:secret, as a Basic value carries it.
func encoded(user, secret string) string {
	return base64.StdEncoding.EncodeToString([]byte(user + ":" + secret))
}

// ignoredValues are the Authorization values 7.x reads no credential from,
// some of which name a user whose password is right, so that a request
// answered as that user could not pass for one answered as anonymous.
func ignoredValues() map[string]string {
	return map[string]string{
		"Basic Og==":            "Basic Og==",
		"blank Basic":           "Basic",
		"lower-case, anonymous": "basic " + encoded("anonymous", "x"),
		"lower-case, user":      "basic " + encoded("user", "pw"),
		"upper-case, admin":     "BASIC " + encoded("admin", "pw"),
		"tab, admin":            "Basic\t" + encoded("admin", "pw"),
		"Bearer alone":          "Bearer",
		"Bearer and a space":    "Bearer ",
		"Bearer and two spaces": "Bearer  ",
		"blank lower-case":      "bearer    ",
		"Bearer and a tab":      "Bearer\t" + encoded("admin", "pw"),
		"Negotiate":             "Negotiate abc",
		"Token":                 "Token abc",
		"Digest":                `Digest username="admin", realm="x", nonce="n", uri="/", response="r"`,
		"a bare value":          encoded("admin", "pw"),
	}
}

// newIgnoredBasicWorld is the item world, with anonymous access on or off,
// an authenticator that verifies tokens, a reference token of admin's, the
// file ignoredFile, the permission that lets anonymous read it, and the
// repositories docker-local and nuget-local.
func newIgnoredBasicWorld(t *testing.T, anonymous bool) (*itemWorld, string) {
	t.Helper()
	var tokens *token.Service
	w := newItemWorld(t, anonymous, func(c *Config) {
		ctx := t.Context()
		support.SeedIdentity(t, c.Store)
		var err error
		if tokens, err = token.New(ctx, c.Store, token.Options{KeyBits: 1024}); err != nil {
			t.Fatal(err)
		}
		c.Tokens = tokens
		if c.Auth, err = authn.NewAuthenticator(c.Store.Users(), c.Store.Settings(), authn.Options{
			Hash: testHash, Tokens: tokens,
		}); err != nil {
			t.Fatal(err)
		}
		for _, cfg := range []repo.Config{
			{Key: "docker-local", Class: repo.Local, PackageType: repo.Docker},
			{Key: "nuget-local", Class: repo.Local, PackageType: repo.NuGet},
		} {
			if err := c.Store.Repos().Create(ctx, *repo.Defaults(&cfg)); err != nil {
				t.Fatal(err)
			}
		}
		if err := c.Store.Permissions().Create(ctx, accesstest.Permission{
			Name: "anonymous-libs",
			Resources: map[api.ResourceType]accesstest.Resource{api.ResourceArtifact: {
				Actions: accesstest.Grants{Users: map[string]api.Actions{
					kernel.AnonymousUser: api.ActionRead,
				}},
				Targets: map[string]accesstest.Target{"libs-local": {Include: []string{"**"}}},
			}},
		}); err != nil {
			t.Fatal(err)
		}
	})
	wantStatus(t, w.do(http.MethodPut, ignoredFile, "admin", ignoredContent), http.StatusCreated)
	issued, err := tokens.Issue(t.Context(), token.Request{
		Username: "admin", IncludeReference: true, ForceRevocable: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return w, issued.ReferenceToken
}

// wantAnswer fails t unless rec has the status, the whole body and, for a
// 401, the Basic challenge.
func wantAnswer(
	t *testing.T,
	what string,
	rec *httptest.ResponseRecorder,
	status int,
	body string,
) {
	t.Helper()
	if rec.Code != status || rec.Body.String() != body {
		t.Errorf("%s: %d %q, want %d %q", what, rec.Code, rec.Body, status, body)
	}
	if got := rec.Header().Get("WWW-Authenticate"); status == http.StatusUnauthorized &&
		got != apierror.BasicChallenge {
		t.Errorf("%s: 401 with challenge %q", what, got)
	}
}

var (
	authRequired   = legacyError(http.StatusUnauthorized, "Authentication is required") + "\n"
	badCredentials = legacyError(http.StatusUnauthorized, "Bad Credentials") + "\n"
)

// TestAccIgnoredBasicIsAnonymous reads a file that anonymous may read with
// each ignored value: served as anonymous while anonymous access is on, so
// even a lower-case value naming "user", who may not read it, gets the
// file, and answered "Authentication is required" while it is off. A
// public route answers whatever the value, as it does without one: the
// anonymous ping interceptor lets a ping through when no Basic header is
// present (AnonymousPingInterceptor, 7.161.26). A well-formed Basic
// credential keeps its answers.
func TestAccIgnoredBasicIsAnonymous(t *testing.T) {
	for _, anonymous := range []bool{true, false} {
		w, _ := newIgnoredBasicWorld(t, anonymous)
		for name, value := range ignoredValues() {
			rec := w.do(http.MethodGet, ignoredFile, "", "", "Authorization", value)
			if anonymous {
				wantAnswer(t, "anonymous on, "+name, rec, http.StatusOK, ignoredContent)
			} else {
				wantAnswer(t, "anonymous off, "+name, rec, http.StatusUnauthorized, authRequired)
			}
			rec = w.do(http.MethodGet, ignoredPing, "", "", "Authorization", value)
			wantAnswer(t, "ping, "+name, rec, http.StatusOK, "OK")
		}
		// A blank X-JFrog-Art-Api is no key either.
		rec := w.do(http.MethodGet, ignoredFile, "", "", "X-JFrog-Art-Api", "  ")
		if anonymous {
			wantAnswer(t, "anonymous on, blank key", rec, http.StatusOK, ignoredContent)
		} else {
			wantAnswer(t, "anonymous off, blank key", rec, http.StatusUnauthorized, authRequired)
		}
		// Kept: "Bearer " and spaces, nine units or more, is a Bearer value
		// to the props filter, which does not verify.
		rec = w.do(http.MethodGet, ignoredFile, "", "", "Authorization", "Bearer   ")
		wantAnswer(t, "Bearer and three spaces", rec, http.StatusUnauthorized, badCredentials)
		// Kept: a well-formed Basic credential is read and verified.
		rec = w.do(
			http.MethodGet,
			ignoredFile,
			"",
			"",
			"Authorization",
			"Basic "+encoded("user", "wrong"),
		)
		wantAnswer(t, "wrong password", rec, http.StatusUnauthorized, badCredentials)
		rec = w.do(
			http.MethodGet,
			ignoredPing,
			"",
			"",
			"Authorization",
			"Basic "+encoded("user", "wrong"),
		)
		wantAnswer(t, "wrong password, ping", rec, http.StatusUnauthorized, badCredentials)
		rec = w.do(http.MethodGet, ignoredFile, "", "", "Authorization", "Basic "+encoded(":", ""))
		wantAnswer(
			t,
			"Basic of an empty name and a colon",
			rec,
			http.StatusUnauthorized,
			badCredentials,
		)
		rec = w.do(http.MethodGet, ignoredFile, "admin", "")
		wantAnswer(t, "right password", rec, http.StatusOK, ignoredContent)
	}
}

// TestAccIgnoredBasicCountsNoFailedLogin sends each kind of ignored value
// twice, enough to suspend a name it were counted against, and then the
// name's first well-formed login: "user" logs in, and the empty name is
// answered as a first wrong password, not suspended. A well-formed login
// of the anonymous name is declined too, while anonymous access is off and
// while it is on, so any number of them suspend nothing, the Access API's
// refusals included: the name's first login through X-NuGet-ApiKey, which is
// verified still, is answered as a first wrong password.
func TestAccIgnoredBasicCountsNoFailedLogin(t *testing.T) {
	w, _ := newIgnoredBasicWorld(t, false)
	wantStatus(t, w.do(http.MethodPut, "/access/api/v1/config/security/user_lock_policy", "admin",
		`{"clientLoginSuspensionEnabled":true,"maxLoginDelayIncorrectAttempts":2,`+
			`"baseLoginDelayMillis":30000,"maxLoginDelayMillis":60000}`,
		"Content-Type", "application/json"), http.StatusOK)
	for _, c := range []struct {
		name, ignored, then string
		status              int
		body                string
	}{
		{
			"user", "basic " + encoded("user", "wrong"), "Basic " + encoded("user", "pw"),
			http.StatusNotFound, signedIn + "\n",
		},
		// The anonymous name is declined.
		{
			"anonymous", "basic " + encoded("anonymous", "x"), "Basic " + encoded("Anonymous", "x"),
			http.StatusUnauthorized, authRequired,
		},
		{"the empty name", "Basic Og==", "Basic " + encoded("", "pw"), http.StatusUnauthorized, badCredentials},
	} {
		for range 2 {
			rec := w.do(http.MethodGet, ignoredAPIKey, "", "", "Authorization", c.ignored)
			wantAnswer(t, c.name+", ignored", rec, http.StatusUnauthorized, authRequired)
		}
		rec := w.do(http.MethodGet, ignoredAPIKey, "", "", "Authorization", c.then)
		wantAnswer(t, c.name+", then well-formed", rec, c.status, c.body)
	}
	if err := w.db.Settings().Put(t.Context(), settings.SettingAnonymousAccess, true); err != nil {
		t.Fatal(err)
	}
	value := "Basic " + encoded("anonymous", "x")
	for range 4 {
		rec := w.do(http.MethodGet, ignoredFile, "", "", "Authorization", value)
		wantAnswer(t, "anonymous, once anonymous access is on", rec, http.StatusOK, ignoredContent)
		rec = accessAsBasic(t, w, http.MethodGet, accessUsers, "anonymous", "x")
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("anonymous on the Access API: %d %s", rec.Code, rec.Body)
		}
	}
	rec := w.do(http.MethodPost, "/artifactory/api/nuget/nuget-local/reindex", "", "",
		"X-NuGet-ApiKey", "anonymous:x")
	wantAnswer(t, "the first login that is verified", rec, http.StatusUnauthorized, badCredentials)
}

const (
	accessPing  = "/access/api/v1/system/ping"
	accessUsers = "/access/api/v2/users"
)

// accessAsBasic sends Basic credentials as they are. w.do would swap the
// password for a token first on the Access API (support.SignIn).
func accessAsBasic(t *testing.T, w *itemWorld, method, path, user, secret string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(`{}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Basic "+encoded(user, secret))
	rec := httptest.NewRecorder()
	w.h.ServeHTTP(rec, r)
	return rec
}

// TestAccBasicAnonymousNameDeclined logs in with the anonymous user name, in
// any case, with any password or none. The request has no credentials: while
// anonymous access is on it is served as anonymous, as captured on JFrog
// 7.184.0, and while it is off it is answered "Authentication is required",
// as 7.161.26's ArtifactoryBasicAuthenticationFilter.acceptFilter declines
// the name ("isAnonAccessEnabled() || !UserInfo.isAnonymous(username)"). A
// ping answers, and a key beside it authenticates and is handed back. No
// failed login is counted, so none of the logins is suspended.
func TestAccBasicAnonymousNameDeclined(t *testing.T) {
	for _, anonymous := range []bool{false, true} {
		w, ref := newIgnoredBasicWorld(t, anonymous)
		for _, name := range []string{"anonymous", "ANONYMOUS", "Anonymous"} {
			for _, secret := range []string{"x", "", "pw"} {
				value := "Basic " + encoded(name, secret)
				file := w.do(http.MethodGet, ignoredFile, "", "", "Authorization", value)
				ping := w.do(http.MethodGet, ignoredPing, "", "", "Authorization", value)
				if anonymous {
					wantAnswer(t, "anonymous on, "+name, file, http.StatusOK, ignoredContent)
				} else {
					wantAnswer(t, "anonymous off, "+name, file, http.StatusUnauthorized, authRequired)
				}
				wantAnswer(t, "ping, "+name, ping, http.StatusOK, "OK")
			}
		}
		value := "Basic " + encoded("anonymous", "x")
		rec := w.do(http.MethodGet, ignoredAPIKey, "", "",
			"Authorization", value, "X-JFrog-Art-Api", ref)
		wantAnswer(t, "beside a key", rec, http.StatusNotFound, signedIn+"\n")
		rec = w.do(http.MethodGet, "/artifactory/api/npm/auth", "", "",
			"Authorization", value, "X-JFrog-Art-Api", ref)
		wantAnswer(t, "npm auth beside a key", rec, http.StatusOK, "_authToken = "+ref+"\n")
		rec = w.do(http.MethodGet, "/artifactory/api/docker/docker-local/v2/auth", "", "",
			"Authorization", value, "X-JFrog-Art-Api", ref)
		wantAnswer(t, "docker auth beside a key", rec, http.StatusOK,
			`{"https://reg.example":{"auth":"`+encoded("admin", ref)+`","email":""}}`+"\n")
	}
}

// TestAccBasicAnonymousNameGainsNothing: the anonymous name with a password
// has the rights of a request without credentials and no other, whatever the
// password is: a word, an administrator's password or an administrator's
// token. Each request is answered as the same one without credentials, with
// anonymous access on and off. No real user's login changes: a wrong password
// is still refused and counted.
func TestAccBasicAnonymousNameGainsNothing(t *testing.T) {
	requests := []struct{ method, path, body string }{
		{http.MethodGet, ignoredFile, ""},
		{http.MethodGet, "/artifactory/api/storage/libs-local/ignored/a.txt", ""},
		// Repositories and rights that anonymous lacks.
		{http.MethodGet, "/artifactory/api/storage/other-local", ""},
		{http.MethodPut, "/artifactory/libs-local/ignored/b.txt", "b"},
		{http.MethodDelete, ignoredFile, ""},
		{http.MethodPut, "/artifactory/api/repositories/made-local", `{"rclass":"local"}`},
		{http.MethodGet, "/artifactory/api/security/users", ""},
		// Routes that answer a signed-in user alone, which hand out credentials.
		{http.MethodGet, ignoredAPIKey, ""},
		{http.MethodGet, "/artifactory/api/security/encryptedPassword", ""},
		{http.MethodPost, legacyTokenPath, ""},
		{http.MethodGet, "/artifactory/api/npm/auth", ""},
		{http.MethodGet, "/artifactory/api/docker/docker-local/v2/auth", ""},
		// The registry challenges for a Bearer token (decision 0031).
		{http.MethodGet, "/artifactory/api/docker/docker-local/v2/", ""},
	}
	for _, anonymous := range []bool{false, true} {
		w, ref := newIgnoredBasicWorld(t, anonymous)
		for _, r := range requests {
			want := w.do(r.method, r.path, "", r.body)
			for what, secret := range map[string]string{
				"a word": "x", "the administrator's password": "pw", "the administrator's token": ref,
			} {
				got := w.do(r.method, r.path, "", r.body, "Authorization", "Basic "+encoded("anonymous", secret))
				if got.Code != want.Code || got.Body.String() != want.Body.String() {
					t.Errorf("anonymous access %t, %s %s with %s: %d %q, want %d %q as without credentials",
						anonymous, r.method, r.path, what, got.Code, got.Body, want.Code, want.Body)
				}
			}
		}
		wantStatus(t, w.do(http.MethodPut, secLockPol, "admin", `{"enabled":true,"loginAttempts":5}`,
			"Content-Type", "application/json"), http.StatusOK)
		w.do(http.MethodGet, ignoredFile, "", "", "Authorization", "Basic "+encoded("anonymous", "x"))
		rec := w.do(http.MethodGet, ignoredFile, "", "", "Authorization", "Basic "+encoded("user", "wrong"))
		wantAnswer(t, "a wrong password", rec, http.StatusUnauthorized, badCredentials)
		for name, want := range map[string]int{"anonymous": 0, "user": 1} {
			if u, err := w.db.Users().Get(t.Context(), name); err != nil || u.FailedLogins != want {
				t.Errorf("anonymous access %t: %s has %d failed logins, want %d: %v",
					anonymous, name, u.FailedLogins, want, err)
			}
		}
	}
}

// TestAccBasicAnonymousNameOnTheAccessAPI: the Access API takes no Basic
// credentials, those of the anonymous name included: 401 on every route, its
// public ping too, while anonymous access is on, as captured on JFrog
// 7.184.0. While it is off they count as none, as everywhere, so the public
// ping answers.
func TestAccBasicAnonymousNameOnTheAccessAPI(t *testing.T) {
	for _, anonymous := range []bool{false, true} {
		w, ref := newIgnoredBasicWorld(t, anonymous)
		for _, secret := range []string{"x", "", "pw", ref} {
			for _, r := range []struct{ method, path string }{
				{http.MethodGet, accessPing},
				{http.MethodGet, accessUsers},
				{http.MethodGet, scimUsers},
				{http.MethodGet, "/access/api/v1/tokens"},
				{http.MethodPost, "/access/api/v1/tokens"},
			} {
				want := http.StatusUnauthorized
				if !anonymous && r.path == accessPing {
					want = http.StatusOK
				}
				if rec := accessAsBasic(t, w, r.method, r.path, "Anonymous", secret); rec.Code != want {
					t.Errorf("anonymous access %t, %s %s: %d %s, want %d",
						anonymous, r.method, r.path, rec.Code, rec.Body, want)
				}
			}
		}
	}
	// token.allow_basic_auth lets a password create a token, not this name.
	on := tokenFixture(t, allowBasicTokens, func(c *Config) {
		if err := c.Store.Settings().Put(t.Context(), settings.SettingAnonymousAccess, true); err != nil {
			t.Fatal(err)
		}
	})
	wantStatus(t, do(t, on, http.MethodPost, "/access/api/v1/tokens", jsonAs(basic("anonymous", "x")), `{}`),
		http.StatusUnauthorized)
}

// TestAccIgnoredBasicBesideAKey sends an ignored value beside another
// credential, which authenticates as if the value were not there: 7.x's
// props filter reads X-JFrog-Art-Api whatever the Authorization header says
// (AuthenticationFilterUtils.getTokenKeyValue, 7.161.26), and the NuGet
// routes read X-NuGet-ApiKey when no Authorization header counts [I]. The
// operations that hand a client its own credential back, npm's .npmrc
// lines and Docker's config.json entry, give the key that authenticated,
// never the ignored value's password, nor the empty token of a blank
// Bearer.
func TestAccIgnoredBasicBesideAKey(t *testing.T) {
	w, ref := newIgnoredBasicWorld(t, false)
	lower := "basic " + encoded("admin", "pw")
	rec := w.do(http.MethodGet, ignoredAPIKey, "", "",
		"Authorization", "Basic Og==", "X-JFrog-Art-Api", ref)
	wantAnswer(t, "Og== and a key", rec, http.StatusNotFound, signedIn+"\n")
	rec = w.do(http.MethodGet, "/artifactory/api/npm/auth", "", "",
		"Authorization", lower, "X-JFrog-Art-Api", ref)
	wantAnswer(t, "npm auth", rec, http.StatusOK, "_authToken = "+ref+"\n")
	rec = w.do(http.MethodGet, "/artifactory/api/docker/docker-local/v2/auth", "", "",
		"Authorization", lower, "X-JFrog-Art-Api", ref)
	wantAnswer(t, "docker auth", rec, http.StatusOK,
		`{"https://reg.example":{"auth":"`+encoded("admin", ref)+`","email":""}}`+"\n")
	for name, value := range map[string]string{"blank Bearer": "Bearer ", "Negotiate": "Negotiate abc"} {
		rec = w.do(http.MethodGet, "/artifactory/api/npm/auth", "", "",
			"Authorization", value, "X-JFrog-Art-Api", ref)
		wantAnswer(t, "npm auth, "+name, rec, http.StatusOK, "_authToken = "+ref+"\n")
		rec = w.do(http.MethodGet, "/artifactory/api/docker/docker-local/v2/auth", "", "",
			"Authorization", value, "X-JFrog-Art-Api", ref)
		wantAnswer(t, "docker auth, "+name, rec, http.StatusOK,
			`{"https://reg.example":{"auth":"`+encoded("admin", ref)+`","email":""}}`+"\n")
	}
	rec = w.do(http.MethodPost, "/artifactory/api/nuget/nuget-local/reindex", "", "",
		"Authorization", "Basic Og==", "X-NuGet-ApiKey", "admin:pw")
	wantAnswer(t, "NuGet key", rec, http.StatusOK,
		"NuGet reindex calculation for repository 'nuget-local' accepted.")
}

// TestAccIgnoredBasicOnTheRegistry sends "Basic Og==" to the Docker
// registry, the case JFrog fixed it for: Docker "as anonymous without
// ~/.dockercfg" (RTFACT-6765), another scheme, and the anonymous name with a
// password, which the token endpoint answers as captured on JFrog 7.184.0. The
// registry challenges
// them as a request without credentials, even while anonymous access is on
// (decision 0031),
// and the token endpoint issues the anonymous token while it is on. The
// registry's own filter is not public [I].
func TestAccIgnoredBasicOnTheRegistry(t *testing.T) {
	const (
		v2        = "/artifactory/api/docker/docker-local/v2/"
		challenge = `Bearer realm="https://reg.example/artifactory/api/docker/docker-local/v2/token",` +
			`service="reg.example"`
		required = `{"errors":[{"code":"UNAUTHORIZED","message":"Authentication is required"}]}` + "\n"
	)
	wantChallenge := func(what string, rec *httptest.ResponseRecorder) {
		t.Helper()
		if rec.Code != http.StatusUnauthorized || rec.Body.String() != required ||
			rec.Header().Get("WWW-Authenticate") != challenge {
			t.Errorf("%s: %d %q %q", what, rec.Code, rec.Body, rec.Header().Get("WWW-Authenticate"))
		}
	}
	for _, anonymous := range []bool{true, false} {
		w, ref := newIgnoredBasicWorld(t, anonymous)
		wantChallenge(
			"v2, Negotiate",
			w.do(http.MethodGet, v2, "", "", "Authorization", "Negotiate abc"),
		)
		for _, value := range []string{
			"Basic Og==", "Basic " + encoded("anonymous", "x"), "Basic " + encoded("Anonymous", ""),
			// An administrator's token gives the name nothing.
			"Basic " + encoded("anonymous", ref),
		} {
			wantChallenge("v2, "+value, w.do(http.MethodGet, v2, "", "", "Authorization", value))
			rec := w.do(
				http.MethodGet,
				v2+"token?scope=repository:x:pull,push",
				"",
				"",
				"Authorization",
				value,
			)
			if !anonymous {
				wantChallenge("token, anonymous off, "+value, rec)
				continue
			}
			var body struct {
				Token       string `json:"token"`
				AccessToken string `json:"access_token"`
			}
			if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &body) != nil ||
				body.Token == "" || body.Token != body.AccessToken {
				t.Fatalf("token, anonymous on, %s: %d %s", value, rec.Code, rec.Body)
			}
			parts := strings.Split(body.Token, ".")
			payload, err := base64.RawURLEncoding.DecodeString(parts[1])
			// Anonymous may not use the repository, so the token grants nothing.
			if err != nil || !strings.Contains(string(payload), `/users/anonymous"`) ||
				strings.Contains(string(payload), "push") {
				t.Fatalf("token, anonymous on, %s: payload %s, %v", value, payload, err)
			}
		}
	}
}
