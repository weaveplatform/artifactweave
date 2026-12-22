package app

import (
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
	{"GET " + oidcidp.GoogleCallbackPath, oidcidp.GoogleCallbackPath + "?state=unknown&code=x", "", "", http.StatusUnauthorized},
	{"GET " + oidcidp.GoogleCallbackPath, oidcidp.GoogleCallbackPath + "?error=access_denied", "", "", http.StatusUnauthorized},
}

// oauthStatusTune mounts the OAuth callbacks on a native-login router over
// fixedOAuth, as serve mounts the runtime's.
func oauthStatusTune(c *RouterConfig) {
	// The provider's endpoints are never reached: no row sends a state
	// it issued.
	si := oidcidp.New(oidcidp.Config{Settings: accesstest.StaticOAuthSettings(accessapi.OAuthProvider{
		Name: "status", Enabled: true, Type: "openId", ClientID: "status",
		AuthURL: "https://idp.invalid/authorize", TokenURL: "https://idp.invalid/token", APIURL: "https://idp.invalid/userinfo",
	}, "status-secret"), SignIn: true, Origin: c.NativeLoginOrigin})
	c.SignInProviders = si.Providers
	c.SignInAdapters = []nativeloginhttp.Adapter{si}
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

// TestAccOAuthLoginRouteStatus runs the callbacks' rows over the status
// fixture, and with native login off proves no callback is mounted (owner
// decision 16): chi's 404, not the failure page.
func TestAccOAuthLoginRouteStatus(t *testing.T) {
	h := statusFixture(t, false, oauthLoginStatusPart.tune)
	for _, c := range oauthLoginCases {
		t.Run(c.path, func(t *testing.T) {
			if w := do(t, h, c.method(), c.path, nil, c.body); w.Code != c.expected {
				t.Fatal(w.Code, w.Body)
			}
		})
	}
	off := statusFixture(t, false, func(c *RouterConfig) { oauthStatusTune(c); c.NativeLoginEnabled = false })
	for _, path := range []string{oidcidp.CallbackPath, oidcidp.GoogleCallbackPath} {
		// No route and no public admission: the API's own 401 envelope,
		// never the sign-in failure page a mounted callback serves.
		if w := do(t, off, http.MethodGet, path+"?state=unknown", nil, ""); w.Code != http.StatusUnauthorized ||
			w.Header().Get("Content-Type") != "application/json" || strings.Contains(w.Body.String(), "Sign-in failed") {
			t.Fatalf("%s with native login off: %d %s", path, w.Code, w.Body)
		}
	}
}
