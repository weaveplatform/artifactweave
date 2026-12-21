package access_test

import (
	"errors"
	"net/http"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
)

// TestAccOAuthSettingsInert proves rule 6's exception: the settings are
// stored and read by nothing. With an enabled integration and provider
// stored, the internal password switch is never written and an internal
// password login still works. OAUTH-02 deletes this test whole, because it
// makes the switch's default and the sign-in real.
func TestAccOAuthSettingsInert(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			w := newOAuthWorld(t, backend)
			w.patch(oauthPlan("corp").body(t), http.StatusOK)
			if got, _ := w.read(); !got.EnableIntegration || len(got.Providers) != 1 || !got.Providers[0].Enabled {
				t.Fatalf("not stored enabled: %+v", got)
			}
			var on bool
			if err := w.rt.Store.Settings().Get(t.Context(), settings.SettingBasicAuthEnabled, &on); !errors.Is(err, kernel.ErrNotFound) {
				t.Fatalf("the internal password switch was written: %v %v", on, err)
			}
			w.wantLogin("the local administrator's password", basic("admin", "pw"), http.StatusNotFound)
			w.wantLogin("a local user's password", basic("dev", devPassword), http.StatusNotFound)
			if rec := do(t, w.h, http.MethodGet, descriptorPath, basic("admin", "pw"), ""); rec.Code != http.StatusOK {
				t.Fatalf("an internal-password request answered %d", rec.Code)
			}
		})
	}
}
