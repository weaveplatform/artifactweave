package httpsso

import (
	"context"
	"errors"
	"strings"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/federated"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
	platformmem "github.com/weaveplatform/artifactweave/internal/platform/store/inmem"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
)

// TestUnitHTTPSSOTrustedProxiesRequired: a change that sets http_sso_proxied
// true is refused, naming the field, while no proxy is trusted, through Put,
// Plan and Apply alike; a stored enabled document stays readable and its
// other fields writable.
func TestUnitHTTPSSOTrustedProxiesRequired(t *testing.T) {
	ctx := t.Context()
	svc, _ := newService(t)
	trusted := 0
	svc.TrustedProxies = func() int { return trusted }
	on := accessapi.HTTPSSOChange{Proxied: ptr(true)}
	for name, err := range map[string]error{
		"put": second(svc.Put(ctx, on)), "plan": second(svc.Plan(ctx, on)), "apply": second(svc.Apply(ctx, on)),
		"nil counter": second(Service{Configs: svc.Configs}.Put(ctx, on)),
	} {
		var invalid *accessapi.HTTPSSOInvalid
		if !errors.As(err, &invalid) || invalid.Field != FieldProxied ||
			err.Error() != "http_sso_proxied: HTTP SSO needs http_sso.trusted_proxies" || !errors.Is(err, kernel.ErrInvalid) {
			t.Errorf("%s: %v, want the trust-list refusal", name, err)
		}
	}
	if snap, _ := svc.Snapshot(ctx); snap.Stored {
		t.Fatal("a refused change was stored")
	}
	if _, err := svc.Put(ctx, accessapi.HTTPSSOChange{Proxied: ptr(false)}); err != nil {
		t.Fatal("disabling needs no trust list:", err)
	}
	trusted = 1
	if _, err := svc.Put(ctx, on); err != nil {
		t.Fatal("enabling with a trust list:", err)
	}
	trusted = 0
	if out, err := svc.Apply(ctx, accessapi.HTTPSSOChange{SyncLDAPGroups: ptr(true)}); err != nil || out != accessapi.HTTPSSOUpdated {
		t.Fatalf("a stored enabled document's other fields: %v, %v", out, err)
	}
	if snap, err := svc.Snapshot(ctx); err != nil || !snap.Enabled {
		t.Fatalf("the stored document is no longer readable as enabled: %+v, %v", snap, err)
	}
}

// TestUnitHTTPSSOInternalPasswordDefault: a write that enables HTTP SSO
// turns the internal password switch off when it was never written, in the
// same transaction, and never overwrites one that was; disabling writes
// nothing.
func TestUnitHTTPSSOInternalPasswordDefault(t *testing.T) {
	ctx := t.Context()
	read := func(t *testing.T, st settings.SettingsStore) (bool, bool) {
		t.Helper()
		var on bool
		err := st.Get(ctx, settings.SettingBasicAuthEnabled, &on)
		if errors.Is(err, kernel.ErrNotFound) {
			return false, false
		}
		if err != nil {
			t.Fatal(err)
		}
		return on, true
	}
	t.Run("unwritten", func(t *testing.T) {
		svc, st := withSettings(t)
		if _, err := svc.Put(ctx, accessapi.HTTPSSOChange{Proxied: ptr(false)}); err != nil {
			t.Fatal(err)
		}
		if _, written := read(t, st); written {
			t.Fatal("a disabled write wrote the switch")
		}
		if _, err := svc.Apply(ctx, accessapi.HTTPSSOChange{Proxied: ptr(true)}); err != nil {
			t.Fatal(err)
		}
		if on, written := read(t, st); !written || on {
			t.Fatalf("enabling left the switch on=%v written=%v, want written off", on, written)
		}
		if _, err := svc.Put(ctx, accessapi.HTTPSSOChange{Proxied: ptr(false)}); err != nil {
			t.Fatal(err)
		}
		if on, _ := read(t, st); on {
			t.Fatal("disabling wrote the switch on; that is the next internal login's")
		}
	})
	t.Run("written_on", func(t *testing.T) {
		svc, st := withSettings(t)
		if err := st.Put(ctx, settings.SettingBasicAuthEnabled, true); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Put(ctx, accessapi.HTTPSSOChange{Proxied: ptr(true)}); err != nil {
			t.Fatal(err)
		}
		if on, _ := read(t, st); !on {
			t.Fatal("an administrator's switch was overwritten")
		}
	})
	t.Run("failures", func(t *testing.T) {
		svc, st := withSettings(t)
		svc.Settings = failingSettings{SettingsStore: st, op: "get"}
		if _, err := svc.Put(ctx, accessapi.HTTPSSOChange{Proxied: ptr(true)}); !errors.Is(err, errStore) {
			t.Fatal("a failed switch read:", err)
		}
		svc.Settings = failingSettings{SettingsStore: st, op: "put"}
		if _, err := svc.Put(ctx, accessapi.HTTPSSOChange{Proxied: ptr(true)}); !errors.Is(err, errStore) {
			t.Fatal("a failed switch write:", err)
		}
	})
}

func withSettings(t *testing.T) (Service, settings.SettingsStore) {
	t.Helper()
	db := memtx.New()
	store := platformmem.New(db)
	return Service{
		Configs: store.Configs(), Settings: store.Settings(), Tx: db,
		Guard: func(context.Context) error { return nil }, TrustedProxies: func() int { return 1 },
	}, store.Settings()
}

type failingSettings struct {
	settings.SettingsStore
	op string
}

func (f failingSettings) Get(ctx context.Context, key string, v any) error {
	if f.op == "get" {
		return errStore
	}
	return f.SettingsStore.Get(ctx, key, v) //nolint:wrapcheck // test double
}

func (f failingSettings) Put(ctx context.Context, key string, v any) error {
	if f.op == "put" {
		return errStore
	}
	return f.SettingsStore.Put(ctx, key, v) //nolint:wrapcheck // test double
}

// TestUnitHTTPSSOProvider: the source lists no provider before settings are
// stored and the one provider after; its settings follow the stored
// document on every call, are disabled while no proxy is trusted, and
// replace the user's ldap-realm groups.
func TestUnitHTTPSSOProvider(t *testing.T) {
	ctx := t.Context()
	svc, _ := newService(t)
	trusted := 1
	svc.TrustedProxies = func() int { return trusted }
	src := Source(svc)
	if ps, err := src(ctx); err != nil || len(ps) != 0 {
		t.Fatalf("before any write: %v, %v", ps, err)
	}
	if _, err := svc.Put(ctx, accessapi.HTTPSSOChange{
		Proxied: ptr(true), AllowUserToAccessProfile: ptr(true), SyncLDAPGroups: ptr(true),
	}); err != nil {
		t.Fatal(err)
	}
	ps, err := src(ctx)
	if err != nil || len(ps) != 1 || ps[0].Ref() != (accessapi.ExternalProvider{Kind: "httpsso", Name: "default"}) {
		t.Fatalf("after a write: %v, %v", ps, err)
	}
	snap, _ := svc.Snapshot(ctx)
	got, err := ps[0].Settings(ctx)
	want := federated.Settings{
		Enabled: true, Revision: snap.Revision, AutoCreate: true, ProfileUpdatable: true, SyncGroups: true,
		ReplaceGroups: true, GroupRealm: model.RealmLDAP, Realm: model.RealmHTTPSSO,
	}
	if err != nil || got != want {
		t.Fatalf("settings %+v, %v, want %+v", got, err, want)
	}
	trusted = 0
	if got, _ := ps[0].Settings(ctx); got.Enabled {
		t.Fatal("enabled with no trusted proxy")
	}
	trusted = 1
	if _, err := svc.Put(ctx, accessapi.HTTPSSOChange{Proxied: ptr(false)}); err != nil {
		t.Fatal(err)
	}
	if got, _ := ps[0].Settings(ctx); got.Enabled || got.Revision == want.Revision {
		t.Fatalf("a provider read before a change answered the old settings: %+v", got)
	}
	// A registry takes the source, and counts it.
	reg := federated.NewRegistry()
	if err := reg.AddSource(accessapi.ExternalHTTPSSO, src); err != nil {
		t.Fatal(err)
	}
	if p, ok, err := reg.Provider(ctx, Ref); err != nil || !ok || p.Ref() != Ref {
		t.Fatalf("the registry does not find the provider: %v %v", ok, err)
	}
	svc.Guard = func(context.Context) error { return errStore }
	if _, err := Source(svc)(ctx); !errors.Is(err, errStore) {
		t.Fatal("a failed source read:", err)
	}
	if _, err := (Provider{Service: svc}).Settings(ctx); !errors.Is(err, errStore) {
		t.Fatal("a failed settings read:", err)
	}
}

// TestUnitHTTPSSOCompare: header spellings compare alike.
func TestUnitHTTPSSOCompare(t *testing.T) {
	for _, name := range spellings("Remote-User") {
		if Compare(name) != "remote-user" {
			t.Errorf("%q compares as %q", name, Compare(name))
		}
	}
	if Compare("X-Remote-Ident") == Compare("X-Remote-User") || !strings.EqualFold(Compare("A_B"), "a-b") {
		t.Fatal("distinct names compare alike")
	}
}

// TestUnitHTTPSSORefSpelling pins the value scim.sign_in_provider takes for
// HTTP SSO: research 45 SR-30 and the configuration reference print it, and
// an operator's configuration file holds it, so renaming the settings key
// would silently leave every provisioned user unable to sign in.
func TestUnitHTTPSSORefSpelling(t *testing.T) {
	if got := Ref.String(); got != "httpsso:default" {
		t.Fatalf("httpsso.Ref = %q, want httpsso:default", got)
	}
}
