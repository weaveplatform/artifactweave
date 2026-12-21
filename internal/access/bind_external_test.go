package access_test

import (
	"context"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/access"
	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
)

// fakeExternal is an accessapi.ExternalIdentities whose providers are
// enabled or not as a test sets.
type fakeExternal struct{ enabled bool }

func (f *fakeExternal) Publish(context.Context, accessapi.ExternalAssertion) (kernel.Principal, error) {
	return kernel.Principal{}, kernel.ErrBadCredentials
}

func (f *fakeExternal) Enabled(context.Context) (bool, error) { return f.enabled, nil }

func TestUnitModuleExternalBinding(t *testing.T) {
	t.Run("nil_external", func(t *testing.T) {
		m, err := access.New(access.Deps{Store: inmem.New()})
		if err != nil {
			t.Fatal(err)
		}
		// Compared as an interface: a typed nil would not equal nil.
		if got := m.API().External; got != nil {
			t.Fatalf("External = %#v, want nil", got)
		}
	})
	t.Run("bound_external", func(t *testing.T) {
		ext := &fakeExternal{}
		m, err := access.New(access.Deps{Store: inmem.New(), External: ext})
		if err != nil {
			t.Fatal(err)
		}
		if got, ok := m.API().External.(*fakeExternal); !ok || got != ext {
			t.Fatalf("External = %#v", m.API().External)
		}
	})
}

// TestUnitLDAPBindingKeepsSwitchOffForExternalProviders: the descriptor's
// LDAP binding (LDAPSettingsOf) counts the registered external providers
// when a change leaves no connection enabled, so the internal password
// switch stays off while one is enabled and is written on with none.
func TestUnitLDAPBindingKeepsSwitchOffForExternalProviders(t *testing.T) {
	url, pattern := "ldap://ldap.example.com", "uid={0}"
	off := false
	for _, c := range []struct {
		name    string
		enabled bool
		wantOn  bool
	}{
		{"external enabled", true, false},
		{"none enabled", false, true},
	} {
		ctx := t.Context()
		st := inmem.New()
		ext := &fakeExternal{enabled: c.enabled}
		b := access.LDAPSettingsOf(st, ext)
		if _, err := b.Apply(ctx, []accessapi.LDAPChange{{Key: "corp", URL: &url, UserDNPattern: &pattern}}); err != nil {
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
		if _, err := b.Apply(ctx, []accessapi.LDAPChange{{Key: "corp", Enabled: &off}}); err != nil {
			t.Fatal(err)
		}
		switchIs("the last connection disabled", c.wantOn)
		if err := st.Settings().Put(ctx, settings.SettingBasicAuthEnabled, false); err != nil {
			t.Fatal(err)
		}
		if _, err := b.Apply(ctx, []accessapi.LDAPChange{{Key: "corp", Delete: true}}); err != nil {
			t.Fatal(err)
		}
		switchIs("the last connection deleted", c.wantOn)
		// The group settings binding is the same binding.
		if _, err := access.LDAPGroupSettingsOf(st, ext).GroupSettings(ctx); err != nil {
			t.Fatal(err)
		}
	}
}
