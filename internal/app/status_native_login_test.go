package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access"
	nativeloginhttp "github.com/weaveplatform/artifactweave/internal/access/adapters/http/login"
	samlsignin "github.com/weaveplatform/artifactweave/internal/access/adapters/saml"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/platform/blob"
)

// Invalid capabilities are independent of request credentials. Positive
// sign-in/consent/exchange and current-authority cases use real SQL stores in
// test/server/access/native_login_test.go; these rows inventory every route.
var nativeLoginCases = []statusCase{
	{"POST /artifactory/api/npm/{repoKey}/-/v1/login", "/artifactory/api/npm/native-status/-/v1/login", "", `{}`, 200},
	{"POST /artifactory/api/npm/{repoKey}/-/v1/login", "/artifactory/api/npm/native-status/-/v1/login", "forged", `{}`, 200},
	{"GET /artifactory/api/npm/{repoKey}/-/v1/done", "/artifactory/api/npm/native-status/-/v1/done?sessionId=unknown", "", "", 400},
	{"GET /ui/native-login", "/ui/native-login?request=unknown", "", "", 400},
	{"POST /ui/native-login", "/ui/native-login?request=unknown", "", "action=approve", 400},
	// An unknown completion, and one presented without its aw_sso_state cookie.
	{"GET /ui/native-login/sso/complete", "/ui/native-login/sso/complete?c=unknown", "", "", 400},
	{"GET /ui/native-login/sso/complete", "/ui/native-login/sso/complete", "", "", 400},
	{"GET /ui/terraform/oauth2/authorize", "/ui/terraform/oauth2/authorize", "", "", 400},
	{"POST /artifactory/api/oauth2/token", "/artifactory/api/oauth2/token", "", "grant_type=authorization_code", 400},
}

func nativeStatusTune(c *RouterConfig) {
	c.NativeLoginEnabled = true
	c.NativeLoginOrigin = "https://login.example"
}

func seedNativeStatus(t *testing.T, db *inmem.Store, _ blob.Store) {
	t.Helper()
	if err := db.Repos().Create(t.Context(), *repo.Defaults(&repo.Config{Key: "native-status", Class: repo.Local, PackageType: repo.NPM})); err != nil {
		t.Fatal(err)
	}
}

var nativeLoginStatusPart = statusPart{
	handwritten: func() map[string]bool {
		out := map[string]bool{}
		for _, c := range nativeLoginCases {
			out[c.route] = true
		}
		return out
	}(),
	rows: func() []statusCase { return nativeLoginCases }, seed: seedNativeStatus, tune: nativeStatusTune,
}

var nativeLoginMatrixPart = matrixPart{
	rows: func() []matrixRow {
		var out []matrixRow
		for _, c := range nativeLoginCases {
			if c.as != "" {
				continue
			}
			out = append(out, matrixRow{route: c.route, path: c.path, body: c.body, who: noCredentials, ok: c.expected, open: true})
		}
		return out
	},
	seed: func(t *testing.T, f *matrixFixture) { seedNativeStatus(t, f.db, nil) }, tune: nativeStatusTune,
}

// Route walks never call this embedded service. Keeping the enabled variant in
// inventory prevents default-off routes silently disappearing from HEAD/ledger
// qualification. Runtime status/authority tests bind the real access module.
//
// It mounts the OAuth callbacks too (oauthStatusTune), so the HEAD
// inventory and the ledger see every route serve mounts.
func nativeRouteInventoryConfig() RouterConfig {
	c := RouterConfig{
		Access: accessapi.API{
			NativeLogin: struct{ accessapi.NativeLogin }{}, MFAPage: struct{ accessapi.MFAPage }{},
			Settings: accessapi.Settings{NativeLoginEnabled: true, NativeLoginOrigin: "https://login.example"},
		},
		// Each provider kind's callbacks, so the route inventories reach
		// them; the routes are mounted whatever the settings hold, and an
		// empty store holds none, so they answer 404.
		SignInAdapters: []nativeloginhttp.Adapter{samlsignin.New(samlsignin.Deps{Settings: access.SAMLServiceOf(inmem.New())})},
	}
	c.NativeLoginOrigin = c.Access.Settings.NativeLoginOrigin
	oauthStatusTune(&c)
	return c
}

func TestUnitNativeLoginDiscoveryRequiresService(t *testing.T) {
	for _, available := range []bool{false, true} {
		cfg := nativeRouteInventoryConfig()
		if !available {
			cfg.Access.NativeLogin = nil
		}
		h := NewRouter(cfg)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/.well-known/terraform.json", nil))
		var doc map[string]json.RawMessage
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &doc) != nil {
			t.Fatal(w.Code, w.Body)
		}
		if (doc["login.v1"] != nil) != available {
			t.Fatal("advertised unserved native approval", available, w.Body)
		}
		if doc["tfe.v2"] == nil || doc["modules.v1"] == nil || doc["providers.v1"] == nil {
			t.Fatal("lost existing discovery entries")
		}
	}
}

func TestAccNativeLoginRouteStatusAndPrincipals(t *testing.T) {
	h := statusFixture(t, false)
	for _, c := range nativeLoginCases {
		t.Run(c.route+"/"+c.as, func(t *testing.T) {
			var headers map[string]string
			if c.as == "forged" {
				headers = map[string]string{"Authorization": "Bearer forged"}
			}
			w := do(t, h, c.method(), c.path, headers, c.body)
			if w.Code != c.expected {
				t.Fatal(w.Code, w.Body)
			}
		})
	}
	for _, r := range nativeLoginMatrixPart.rows() {
		t.Run(r.route+"/principals", func(t *testing.T) {
			f := newMatrixFixture(t)
			for _, p := range matrixPrincipals {
				if got, body := f.call(t, r, p); got != r.want(p) {
					t.Fatal(p.name, got, r.want(p), body)
				}
			}
		})
	}
}

// withMFAPage binds the access module as withAccess would, with mfa.enabled
// off so the fixture's Basic credentials still work, and takes the /ui/mfa
// page alone from a module whose authenticator has it on: the page is
// mounted only then.
func withMFAPage(t *testing.T) func(*RouterConfig) {
	return func(c *RouterConfig) {
		*c = withAccess(*c)
		on, err := authn.NewAuthenticator(c.Store.Users(), c.Store.Settings(), authn.Options{Hash: testHash, MFA: true})
		if err != nil {
			t.Fatal(err)
		}
		m, err := access.New(access.Deps{Store: c.Store, Authenticator: on, Tokens: c.Tokens})
		if err != nil {
			t.Fatal(err)
		}
		c.Access.MFAPage = m.API().MFAPage
	}
}

// TestAccMFAPageRouteStatus: /ui/mfa answers GET with no session with the
// sign-in form, refuses a POST without the exact Origin or with an unknown
// action, and is public whatever credentials are sent (P21 ID-04).
func TestAccMFAPageRouteStatus(t *testing.T) {
	h := statusFixture(t, false, nativeStatusTune, withMFAPage(t))
	form := map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Origin": "https://login.example"}
	foreign := map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Origin": "https://evil.example"}
	for _, c := range []struct {
		name, method, body string
		headers            map[string]string
		want               int
	}{
		{"get_form", http.MethodGet, "", nil, 200},
		{"get_forged_bearer", http.MethodGet, "", map[string]string{"Authorization": "Bearer forged"}, 200},
		{"post_foreign_origin", http.MethodPost, "action=login&username=user&password=pw", foreign, 400},
		{"post_no_origin", http.MethodPost, "action=login", map[string]string{"Content-Type": "application/x-www-form-urlencoded"}, 400},
		{"post_unknown_action", http.MethodPost, "action=reset", form, 400},
		{"post_confirm_without_session", http.MethodPost, "action=confirm&csrf=x&code=123456", form, 400},
		// HEAD is no public method of the page, so authentication answers
		// an anonymous one; an authenticated HEAD gets 405
		// (TestAccHeadAnswersHandwrittenGets).
		{"head_anonymous", http.MethodHead, "", nil, 401},
	} {
		t.Run(c.name, func(t *testing.T) {
			if w := do(t, h, c.method, "/ui/mfa", c.headers, c.body); w.Code != c.want {
				t.Fatal(w.Code, w.Body)
			}
		})
	}
}
