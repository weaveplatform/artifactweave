package ldap

import (
	"context"
	"errors"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
	platformmem "github.com/weaveplatform/artifactweave/internal/platform/store/inmem"
	"github.com/weaveplatform/artifactweave/internal/platform/tx/memtx"
)

func TestUnitLoginsEnabled(t *testing.T) {
	w := newLoginWorld(t)
	ctx := t.Context()
	for _, step := range []struct {
		set  func(*accessapi.LDAPChange)
		want bool
	}{
		{nil, false},
		{func(ch *accessapi.LDAPChange) { ch.Enabled = ptr(false) }, false},
		{func(ch *accessapi.LDAPChange) { ch.Key = "on" }, true},
	} {
		if step.set != nil {
			ch := searchChange("off")
			step.set(&ch)
			if _, err := w.svc.Create(ctx, ch); err != nil {
				t.Fatal(err)
			}
		}
		if on, err := w.logins.Enabled(ctx); err != nil || on != step.want {
			t.Fatalf("Enabled %t %v, want %t", on, err, step.want)
		}
	}
	svc := w.svc
	svc.Configs = failingConfigs{ConfigStore: w.svc.Configs, op: "list"}
	if _, err := NewLogins(svc, w.dir, LoginOptions{}).Enabled(ctx); !errors.Is(err, errStore) {
		t.Fatalf("Enabled with a failing list: %v", err)
	}
}

// TestUnitEnablingTurnsInternalPasswordsOff: writing an enabled connection
// turns internal password login off while the switch was never written, in
// the connection's own write, and never overwrites an administrator's
// choice; a disabled connection leaves the switch alone.
func TestUnitEnablingTurnsInternalPasswordsOff(t *testing.T) {
	ctx := context.Background()
	db := memtx.New()
	store := platformmem.New(db)
	svc := Service{Configs: store.Configs(), Settings: store.Settings()}
	stored := func() (bool, error) {
		var on bool
		err := store.Settings().Get(ctx, settings.SettingBasicAuthEnabled, &on)
		return on, err
	}
	off := searchChange("off")
	off.Enabled = ptr(false)
	if _, err := svc.Create(ctx, off); err != nil {
		t.Fatal(err)
	}
	if _, err := stored(); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatal("a disabled connection wrote the switch", err)
	}
	if _, err := svc.Apply(ctx, []accessapi.LDAPChange{searchChange("corp")}); err != nil {
		t.Fatal(err)
	}
	if on, err := stored(); err != nil || on {
		t.Fatalf("after the first enabled connection: %t %v", on, err)
	}
	// An administrator turns internal passwords back on; later writes keep it.
	if err := store.Settings().Put(ctx, settings.SettingBasicAuthEnabled, true); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Replace(ctx, searchChange("corp")); err != nil {
		t.Fatal(err)
	}
	if on, err := stored(); err != nil || !on {
		t.Fatalf("a later write overwrote the administrator's choice: %t %v", on, err)
	}
	// Without Settings nothing is read or written.
	if _, err := (Service{Configs: store.Configs()}).Create(ctx, searchChange("bare")); err != nil {
		t.Fatal(err)
	}
	for op, broken := range map[string]Service{
		"get": {Configs: store.Configs(), Settings: failingSettings{store.Settings(), "get"}},
		"put": {Configs: store.Configs(), Settings: failingSettings{store.Settings(), "put"}},
	} {
		if err := store.Settings().Delete(ctx, settings.SettingBasicAuthEnabled); err != nil &&
			!errors.Is(err, kernel.ErrNotFound) {
			t.Fatal(err)
		}
		if _, err := broken.Replace(ctx, searchChange("corp")); !errors.Is(err, errStore) {
			t.Fatalf("a failing %s: %v", op, err)
		}
	}
}

// TestUnitNoConnectionTurnsInternalPasswordsOn: a change that leaves no
// connection enabled writes a switch that is off back on, as 7.161.26's
// SecurityServiceImpl.reload does through
// SecurityUtils.forceEnableBasicAuthIfNeeded, and one that leaves a
// connection enabled keeps it off. A descriptor's changes are judged
// together, once.
func TestUnitNoConnectionTurnsInternalPasswordsOn(t *testing.T) {
	ctx := context.Background()
	store := platformmem.New(memtx.New())
	svc := Service{Configs: store.Configs(), Settings: store.Settings()}
	setOff := func() {
		t.Helper()
		if err := store.Settings().Put(ctx, settings.SettingBasicAuthEnabled, false); err != nil {
			t.Fatal(err)
		}
	}
	want := func(what string, wantOn bool) {
		t.Helper()
		var on bool
		if err := store.Settings().Get(ctx, settings.SettingBasicAuthEnabled, &on); err != nil || on != wantOn {
			t.Fatalf("%s: the switch reads %t %v, want %t", what, on, err, wantOn)
		}
	}
	for _, key := range []string{"a", "b"} {
		if _, err := svc.Create(ctx, searchChange(key)); err != nil {
			t.Fatal(err)
		}
	}
	want("two enabled connections", false)
	disable := searchChange("a")
	disable.Enabled = ptr(false)
	if _, err := svc.Replace(ctx, disable); err != nil {
		t.Fatal(err)
	}
	want("one connection left enabled", false)
	if err := svc.Delete(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	want("the last enabled connection deleted", true)
	setOff()
	if _, err := svc.Replace(ctx, disable); err != nil {
		t.Fatal(err)
	}
	want("a write with none enabled", true)
	// Deleting one connection while creating another enabled one keeps
	// the switch off: only the end state counts.
	setOff()
	if _, err := svc.Apply(ctx, []accessapi.LDAPChange{{Key: "a", Delete: true}, searchChange("c")}); err != nil {
		t.Fatal(err)
	}
	want("a descriptor that swaps connections", false)
	if _, err := svc.Apply(ctx, []accessapi.LDAPChange{{Key: "c", Delete: true}}); err != nil {
		t.Fatal(err)
	}
	want("a descriptor that deletes the last one", true)
	setOff()
	for op, broken := range map[string]Service{
		"settings get": {Configs: store.Configs(), Settings: failingSettings{store.Settings(), "get"}},
		"settings put": {Configs: store.Configs(), Settings: failingSettings{store.Settings(), "put"}},
		"list":         {Configs: failingConfigs{ConfigStore: store.Configs(), op: "list"}, Settings: store.Settings()},
	} {
		if _, err := broken.Apply(ctx, nil); !errors.Is(err, errStore) {
			t.Errorf("a failing %s: %v", op, err)
		}
	}
	want("after the failures", false)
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

// TestUnitLDAPWriteKeepsSwitchOffForExternalProviders: the write-time
// force-on (forceInternalPasswords) counts the registered external
// providers (ExternalEnabled, research 44 XR-08): while one is enabled,
// disabling or deleting the last connection keeps the switch off; with
// none, it writes it on as before; a failed read writes nothing.
func TestUnitLDAPWriteKeepsSwitchOffForExternalProviders(t *testing.T) {
	for _, c := range []struct {
		name    string
		enabled bool
		err     error
		wantOn  bool
	}{
		{"external_enabled", true, nil, false},
		{"none_enabled", false, nil, true},
		{"unreadable", false, errStore, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			store := platformmem.New(memtx.New())
			asked := 0
			svc := Service{
				Configs: store.Configs(), Settings: store.Settings(),
				ExternalEnabled: func(context.Context) (bool, error) { asked++; return c.enabled, c.err },
			}
			if _, err := svc.Create(ctx, searchChange("a")); err != nil {
				t.Fatal(err)
			}
			want := func(what string) {
				t.Helper()
				var on bool
				if err := store.Settings().Get(ctx, settings.SettingBasicAuthEnabled, &on); err != nil || on != c.wantOn {
					t.Fatalf("%s: the switch reads %t %v, want %t", what, on, err, c.wantOn)
				}
			}
			disable := searchChange("a")
			disable.Enabled = ptr(false)
			if _, err := svc.Replace(ctx, disable); err != nil {
				t.Fatalf("disabling the last connection: %v", err)
			}
			want("the last connection disabled")
			if err := store.Settings().Put(ctx, settings.SettingBasicAuthEnabled, false); err != nil {
				t.Fatal(err)
			}
			if err := svc.Delete(ctx, "a"); err != nil {
				t.Fatalf("deleting the last connection: %v", err)
			}
			want("the last connection deleted")
			if asked == 0 {
				t.Fatal("ExternalEnabled was never asked")
			}
		})
	}
}
