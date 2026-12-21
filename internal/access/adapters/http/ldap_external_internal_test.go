package accesshttp

import (
	"context"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	accessgen "github.com/weaveplatform/artifactweave/internal/platform/gen/access"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
)

// fakeExternal is an accessapi.ExternalIdentities whose providers are
// enabled or not as the test sets.
type fakeExternal struct{ enabled bool }

func (f fakeExternal) Publish(context.Context, accessapi.ExternalAssertion) (kernel.Principal, error) {
	return kernel.Principal{}, kernel.ErrBadCredentials
}

func (f fakeExternal) Enabled(context.Context) (bool, error) { return f.enabled, nil }

// TestAccLDAPRESTKeepsSwitchOffForExternalProviders: the Access LDAP REST
// writes (ldapTx) count Deps.API.External's providers when they leave no
// connection enabled: disabling, then deleting, the last enabled
// connection keeps the internal password switch off while one is enabled,
// and writes it on with none (research 44, XR-08).
func TestAccLDAPRESTKeepsSwitchOffForExternalProviders(t *testing.T) {
	for _, c := range []struct {
		name    string
		enabled bool
		wantOn  bool
	}{
		{"external enabled", true, false},
		{"none enabled", false, true},
	} {
		ctx := kernel.WithPrincipal(t.Context(), kernel.Principal{Name: "admin", Admin: true})
		st := inmem.New()
		s := AccessService{accessState{deps: Deps{Store: st, API: accessapi.API{External: fakeExternal{c.enabled}}}}}
		key, url, pattern, off := "corp", "ldap://ldap.example.com", "uid={0}", false
		if _, err := s.CreateLdapSettings(ctx, accessgen.CreateLdapSettingsRequestObject{
			Body: &accessgen.CreateLdapSettingsJSONRequestBody{Key: key, LdapUrl: url, UserDnPattern: &pattern},
		}); err != nil {
			t.Fatal(err)
		}
		switchIs := func(what string, want bool) {
			t.Helper()
			var on bool
			if err := st.Settings().Get(ctx, settings.SettingBasicAuthEnabled, &on); err != nil || on != want {
				t.Fatalf("%s, %s: the switch reads %t %v, want %t", c.name, what, on, err, want)
			}
		}
		switchIs("after the first connection", false)
		if _, err := s.UpdateLdapSettings(ctx, accessgen.UpdateLdapSettingsRequestObject{
			Body: &accessgen.LdapSettings{Key: &key, LdapUrl: &url, UserDnPattern: &pattern, Enabled: &off},
		}); err != nil {
			t.Fatal(err)
		}
		switchIs("the last connection disabled", c.wantOn)
		if err := st.Settings().Put(ctx, settings.SettingBasicAuthEnabled, false); err != nil {
			t.Fatal(err)
		}
		if _, err := s.DeleteLdapSettings(ctx, accessgen.DeleteLdapSettingsRequestObject{Key: key}); err != nil {
			t.Fatal(err)
		}
		switchIs("the last connection deleted", c.wantOn)
	}
}
