package identity_test

import (
	"context"
	"errors"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/access/core/identity"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/app/adapters/inmem"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
)

var errPolicyStore = errors.New("policy store failed")

// faultyPolicyStore fails the guard, the write of one setting or the unlock.
type faultyPolicyStore struct {
	identity.SecurityPolicyStore
	guard, unlock bool
	key           string
}

func (s faultyPolicyStore) Projects() port.ProjectStore {
	return faultyPolicyGuard{ProjectStore: s.SecurityPolicyStore.Projects(), fail: s.guard}
}

func (s faultyPolicyStore) Users() port.UserStore {
	return faultyPolicyUsers{UserStore: s.SecurityPolicyStore.Users(), fail: s.unlock}
}

func (s faultyPolicyStore) Settings() settings.SettingsStore {
	return faultyPolicySettings{SettingsStore: s.SecurityPolicyStore.Settings(), key: s.key}
}

type faultyPolicyGuard struct {
	port.ProjectStore
	fail bool
}

func (g faultyPolicyGuard) Guard(ctx context.Context) error {
	if g.fail {
		return errPolicyStore
	}
	return g.ProjectStore.Guard(ctx) //nolint:wrapcheck // a pass-through test double
}

type faultyPolicyUsers struct {
	port.UserStore
	fail bool
}

func (u faultyPolicyUsers) Unlock(ctx context.Context, names ...string) error {
	if u.fail {
		return errPolicyStore
	}
	return u.UserStore.Unlock(ctx, names...) //nolint:wrapcheck // a pass-through test double
}

type faultyPolicySettings struct {
	settings.SettingsStore
	key string
}

func (s faultyPolicySettings) Put(ctx context.Context, key string, v any) error {
	if key == s.key {
		return errPolicyStore
	}
	return s.SettingsStore.Put(ctx, key, v) //nolint:wrapcheck // a pass-through test double
}

// TestUnitCheckSecurityPolicy: the descriptor's policy is held to the REST
// APIs' rules, a missing loginAttempts is the default, and each refusal
// names the descriptor's section beside the rule's field.
func TestUnitCheckSecurityPolicy(t *testing.T) {
	got, err := identity.CheckSecurityPolicy(accessapi.SecurityPolicy{PasswordMaxAge: 1, Encryption: accessapi.EncryptionRequired})
	if err != nil || got.LoginAttempts != authn.DefaultLoginAttempts {
		t.Fatalf("CheckSecurityPolicy with no loginAttempts = %+v, %v", got, err)
	}
	for p, want := range map[accessapi.SecurityPolicy]string{
		{LoginAttempts: -1, PasswordMaxAge: 1, Encryption: "supported"}: "security.userLockPolicy: loginAttempts must be at least 1",
		{LoginAttempts: 1, Encryption: "supported"}:                     "security.passwordSettings.expirationPolicy: passwordMaxAge must be at least 1 day",
		{LoginAttempts: 1, PasswordMaxAge: 1, Encryption: "sometimes"}:  "security.passwordSettings: encryptionPolicy must be REQUIRED, SUPPORTED or UNSUPPORTED",
	} {
		_, err := identity.CheckSecurityPolicy(p)
		var refused *accessapi.SecurityPolicyInvalid
		if !errors.As(err, &refused) || !errors.Is(err, kernel.ErrInvalid) || err.Error() != want {
			t.Errorf("%+v: %v, want %q", p, err, want)
		}
		// A refused policy is never written.
		st := inmem.New()
		if err := identity.SetSecurityPolicy(t.Context(), st, p); !errors.Is(err, kernel.ErrInvalid) {
			t.Errorf("SetSecurityPolicy %+v: %v", p, err)
		}
		var lock model.UserLockPolicy
		if err := st.Settings().Get(t.Context(), settings.SettingUserLockPolicy, &lock); !errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("a refused policy wrote the lock policy: %+v, %v", lock, err)
		}
	}
}

// TestUnitSetSecurityPolicy: the four settings are written as checked, in
// the caller's transaction; turning locking off unlocks every user in that
// same transaction, and leaving it on unlocks nobody.
func TestUnitSetSecurityPolicy(t *testing.T) {
	ctx := t.Context()
	lockedUser := func(t *testing.T) *inmem.Store {
		t.Helper()
		st := inmem.New()
		if err := st.Users().Create(ctx, model.User{Name: "ann", Status: model.UserLocked}); err != nil {
			t.Fatal(err)
		}
		return st
	}
	locked := func(t *testing.T, st *inmem.Store) int {
		t.Helper()
		names, err := st.Users().Locked(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return len(names)
	}
	on := accessapi.SecurityPolicy{
		LockEnabled: true, PasswordMaxAge: 30, ExpirationEnabled: true, NotifyByEmail: true,
		Encryption: accessapi.EncryptionRequired, HideUnauthorizedResources: true,
	}

	st := lockedUser(t)
	if err := identity.SetSecurityPolicy(ctx, st, on); err != nil {
		t.Fatal(err)
	}
	var (
		lock       model.UserLockPolicy
		expiry     model.PasswordExpirationPolicy
		encryption accessapi.PasswordEncryption
		hide       bool
	)
	for key, into := range map[string]any{
		settings.SettingUserLockPolicy: &lock, settings.SettingPasswordExpirationPolicy: &expiry,
		settings.SettingPasswordEncryption: &encryption, settings.SettingHideUnauthorizedResources: &hide,
	} {
		if err := st.Settings().Get(ctx, key, into); err != nil {
			t.Fatalf("%s: %v", key, err)
		}
	}
	// The stored attempts are the checked default, not the zero given.
	if lock != (model.UserLockPolicy{Enabled: true, LoginAttempts: authn.DefaultLoginAttempts}) ||
		expiry != (model.PasswordExpirationPolicy{Enabled: true, MaxAgeDays: 30, NotifyByEmail: true}) ||
		encryption != accessapi.EncryptionRequired || !hide {
		t.Errorf("stored %+v, %+v, %q, %v", lock, expiry, encryption, hide)
	}
	if locked(t, st) != 1 {
		t.Error("a policy with locking on unlocked a user")
	}

	off := on
	off.LockEnabled = false
	errRollback := errors.New("roll back")
	err := st.Tx(ctx, func(ctx context.Context) error {
		if err := identity.SetSecurityPolicy(ctx, st, off); err != nil {
			return err
		}
		return errRollback
	})
	if !errors.Is(err, errRollback) || locked(t, st) != 1 {
		t.Fatalf("a rolled-back policy: %v, %d locked; want the unlock rolled back with the write", err, locked(t, st))
	}
	if err := identity.SetSecurityPolicy(ctx, st, off); err != nil || locked(t, st) != 0 {
		t.Fatalf("turning locking off = %v, %d still locked", err, locked(t, st))
	}

	// Every failure is the store's own, unwrapped, and keeps nothing: not
	// the settings written before it, and no unlock.
	for name, f := range map[string]faultyPolicyStore{
		"guard":      {guard: true},
		"lock":       {key: settings.SettingUserLockPolicy},
		"expiration": {key: settings.SettingPasswordExpirationPolicy},
		"encryption": {key: settings.SettingPasswordEncryption},
		"hide":       {key: settings.SettingHideUnauthorizedResources},
		"unlock":     {unlock: true},
	} {
		st := lockedUser(t)
		f.SecurityPolicyStore = st
		err := identity.SetSecurityPolicy(ctx, f, off)
		if err != errPolicyStore { //nolint:errorlint // the store's error, returned as it is
			t.Errorf("%s: SetSecurityPolicy = %v, want the store's error unwrapped", name, err)
		}
		if locked(t, st) != 1 {
			t.Errorf("%s: a failed policy unlocked a user", name)
		}
		var lock model.UserLockPolicy
		if err := st.Settings().Get(ctx, settings.SettingUserLockPolicy, &lock); !errors.Is(err, kernel.ErrNotFound) {
			t.Errorf("%s: a failed policy kept the lock policy: %+v, %v", name, lock, err)
		}
	}
}
