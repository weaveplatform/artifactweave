package access_test

import (
	"errors"
	"net/http"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	platformsettings "github.com/weaveplatform/artifactweave/internal/platform/settings"
)

// TestAccSAMLSettingsInert proves SAML-01's settings are stored and inert: an
// enabled setting and the enabled general switch neither write the internal
// password switch (which JFrog turns off by default when SSO is enabled, a
// default SAML-02 owns together with the sign-in that replaces passwords) nor
// open a sign-in route. SAML-02 retires this file and moves the Basic-login
// assertion into TestAccSAMLInternalPasswordDefault.
func TestAccSAMLSettingsInert(t *testing.T) {
	eachBackend(t, func(t *testing.T, backend string) {
		rt, h, _ := samlRuntime(t, backend)
		adminAuth := basic("admin", "pw")
		ldapCall(t, h, http.MethodPost, samlPath, adminAuth, samlPlan("Default").body(t), http.StatusCreated)
		ldapCall(t, h, http.MethodPut, samlPath+"/general_settings", adminAuth, `{"enable":true}`, http.StatusNoContent)
		var on bool
		if err := rt.Store.Settings().Get(t.Context(), platformsettings.SettingBasicAuthEnabled, &on); !errors.Is(err, kernel.ErrNotFound) {
			t.Fatalf("an enabled SAML setting wrote the internal password switch: %v %t", err, on)
		}
		ldapCall(t, h, http.MethodGet, "/artifactory/api/system/ping", adminAuth, "", http.StatusOK)
		ldapCall(t, h, http.MethodGet, samlPath+"/Default", adminAuth, "", http.StatusOK)
		// No sign-in route exists yet. This holds at the base revision too:
		// it guards against an early route, not against this ticket's code.
		ldapCall(t, h, http.MethodGet, "/ui/api/v1/auth/saml/loginResponse/Default", adminAuth, "", http.StatusNotFound)
		ldapCall(t, h, http.MethodPost, "/ui/api/v1/auth/saml/loginResponse/Default", adminAuth, "", http.StatusNotFound)
	})
}
