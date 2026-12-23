package app

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access/accesstest"
	nativeloginhttp "github.com/weaveplatform/artifactweave/internal/access/adapters/http/login"
	"github.com/weaveplatform/artifactweave/internal/access/adapters/oidcidp"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
)

// oauthLoginCases are the OAuth callbacks' rows: each answers a state no
// sign-in issued with the provider-failure page, 401 (ID-03's Complete),
// for every caller. Sign-ins that complete are proven over real stores and
// providers in test/server/access/oauth_login_test.go. POST
// /artifactory/api/oauth2/token keeps its row in nativeLoginCases.
var oauthLoginCases = []statusCase{
	{"GET " + oidcidp.CallbackPath, oidcidp.CallbackPath + "?state=unknown&code=x", "", "", http.StatusUnauthorized},
	{"GET " + oidcidp.CallbackPath, oidcidp.CallbackPath, "", "", http.StatusUnauthorized},
	{"GET " + oidcidp.CallbackPath, oidcidp.CallbackPath + "?error=access_denied", "", "", http.StatusUnauthorized},
	// Back-channel logout (XR-12) answers a request with no logout token,
	// or one that is no JWT, 400 with the spec's JSON error, for every
	// caller: the provider calls it without credentials.
	{"POST " + oidcidp.BackchannelPath, backchannel, "", "", http.StatusBadRequest},
	{"POST " + oidcidp.BackchannelPath, backchannel, "", "logout_token=a.b", http.StatusBadRequest},
}

var backchannel = strings.Replace(oidcidp.BackchannelPath, "{provider}", "status", 1)

// oauthStatusTune mounts the OAuth callbacks on a native-login router over
// fixedOAuth, as serve mounts the runtime's.
func oauthStatusTune(c *RouterConfig) {
	// The status fixture runs every part's tune and then a test's own, so a
	// second call must not mount the callbacks twice (CheckAdapters refuses
	// a duplicate route and native login then mounts nothing).
	for _, a := range c.SignInAdapters {
		if _, ok := a.(*oidcidp.SignIn); ok {
			return
		}
	}
	// The provider's endpoints are never reached: no row sends a state
	// it issued.
	si := oidcidp.New(oidcidp.Config{Settings: accesstest.StaticOAuthSettings(accessapi.OAuthProvider{
		Name: "status", Enabled: true, Type: "openId", ClientID: "status",
		AuthURL: "https://idp.invalid/authorize", TokenURL: "https://idp.invalid/token", APIURL: "https://idp.invalid/userinfo",
	}, "status-secret"), SignIn: true, Origin: c.NativeLoginOrigin})
	// Added to whatever another kind's tune mounted, as the runtime's
	// signIn lists every kind.
	before := c.SignInProviders
	c.SignInProviders = func(ctx context.Context) []nativeloginhttp.Provider {
		var out []nativeloginhttp.Provider
		if before != nil {
			out = before(ctx)
		}
		return append(out, si.Providers(ctx)...)
	}
	c.SignInAdapters = append(c.SignInAdapters, si)
}

var oauthLoginStatusPart = statusPart{
	handwritten: func() map[string]bool {
		out := map[string]bool{}
		for _, c := range oauthLoginCases {
			out[c.route] = true
		}
		return out
	}(),
	rows: func() []statusCase { return oauthLoginCases },
	tune: func(c *RouterConfig) { nativeStatusTune(c); oauthStatusTune(c) },
}

var oauthLoginMatrixPart = matrixPart{
	rows: func() []matrixRow {
		out := make([]matrixRow, 0, len(oauthLoginCases))
		for _, c := range oauthLoginCases {
			out = append(out, matrixRow{route: c.route, path: c.path, who: noCredentials, ok: c.expected, open: true})
		}
		return out
	},
	tune: func(c *RouterConfig) { nativeStatusTune(c); oauthStatusTune(c) },
}

// googleAuthPath is the auth/ path of JFrog's self-hosted Google example,
// which research 44 XR-15 reads as a typing slip: no route serves it.
const googleAuthPath = "/artifactory/api/auth/oauth2/loginResponse"

// TestAccOAuthLoginRouteStatus runs the callbacks' rows over the status
// fixture, and with native login off proves no callback is mounted (owner
// decision 16): the API's 401, not the failure page or logout's 400. With
// it on, Google's former auth/ path answers as a path no route serves.
func TestAccOAuthLoginRouteStatus(t *testing.T) {
	h := statusFixture(t, false, oauthLoginStatusPart.tune)
	for _, c := range oauthLoginCases {
		t.Run(c.path, func(t *testing.T) {
			if w := do(t, h, c.method(), c.path, nil, c.body); w.Code != c.expected {
				t.Fatal(w.Code, w.Body)
			}
		})
	}
	t.Run("google-auth-path-unrouted", func(t *testing.T) {
		// Each caller gets at the auth/ path what it gets at a path no
		// route serves, and never the failure page a callback serves.
		unrouted := "/artifactory/api/no-such-route/oauth2/loginResponse"
		for _, who := range []map[string]string{nil, basic("user", "pw")} {
			got := do(t, h, http.MethodGet, googleAuthPath+"?state=unknown&code=x", who, "")
			want := do(t, h, http.MethodGet, unrouted+"?state=unknown&code=x", who, "")
			// The not-found envelope names the request path, so the bodies
			// are compared with the auth/ path put where the other was.
			wantBody := strings.ReplaceAll(want.Body.String(), unrouted, googleAuthPath)
			if got.Code != want.Code || got.Header().Get("Content-Type") != want.Header().Get("Content-Type") ||
				got.Body.String() != wantBody || strings.Contains(got.Body.String(), "Sign-in failed") {
				t.Fatalf("auth/ path %d %q %s, unrouted %d %q %s", got.Code, got.Header().Get("Content-Type"), got.Body,
					want.Code, want.Header().Get("Content-Type"), want.Body)
			}
			t.Logf("auth/ path as %v: %d, as an unrouted path", who != nil, got.Code)
		}
	})
	off := statusFixture(t, false, func(c *RouterConfig) { oauthStatusTune(c); c.NativeLoginEnabled = false })
	// No route and no public admission: the API's own 401 envelope, never
	// the sign-in failure page a mounted callback serves.
	if w := do(t, off, http.MethodGet, oidcidp.CallbackPath+"?state=unknown", nil, ""); w.Code != http.StatusUnauthorized ||
		w.Header().Get("Content-Type") != "application/json" || strings.Contains(w.Body.String(), "Sign-in failed") {
		t.Fatalf("%s with native login off: %d %s", oidcidp.CallbackPath, w.Code, w.Body)
	}
	if w := do(t, off, http.MethodPost, backchannel, nil, "logout_token=a.b"); w.Code != http.StatusUnauthorized ||
		strings.Contains(w.Body.String(), "invalid_request") {
		t.Fatalf("back-channel logout with native login off: %d %s", w.Code, w.Body)
	}
}
