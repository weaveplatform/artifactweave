package identity

import (
	"context"
	"strings"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
)

// SecurityPolicyStore is what SetSecurityPolicy writes: the settings that
// hold the account policies, the users it unlocks, the project guard and
// their unit of work. It is narrower than Store, whose event outbox the
// module root's store does not have.
type SecurityPolicyStore interface {
	Tx(ctx context.Context, fn func(ctx context.Context) error) error
	Projects() port.ProjectStore
	Users() port.UserStore
	Settings() settings.SettingsStore
}

// CheckSecurityPolicy checks the descriptor's baseline security policy by
// the rules the account policies' own setters apply, and returns it with the
// default login attempts filled in. A refusal is an
// *accessapi.SecurityPolicyInvalid naming the descriptor's section.
func CheckSecurityPolicy(p accessapi.SecurityPolicy) (accessapi.SecurityPolicy, error) {
	lock, err := CheckLockPolicy(model.UserLockPolicy{Enabled: p.LockEnabled, LoginAttempts: p.LoginAttempts})
	if err != nil {
		return p, refusal("userLockPolicy", err)
	}
	p.LoginAttempts = lock.LoginAttempts
	if err := CheckExpirationPolicy(expiration(p)); err != nil {
		return p, refusal("passwordSettings.expirationPolicy", err)
	}
	if err := CheckPasswordEncryption(p.Encryption); err != nil {
		return p, refusal("passwordSettings", err)
	}
	return p, nil
}

// SetSecurityPolicy checks p and writes its four settings in one guarded
// transaction, so every surface accepts, stores and enforces one policy. The
// store's and the guard's errors pass through unwrapped, unlike the
// Service's setters: the descriptor's callers match them as the store gave
// them.
func SetSecurityPolicy(ctx context.Context, st SecurityPolicyStore, p accessapi.SecurityPolicy) error {
	p, err := CheckSecurityPolicy(p)
	if err != nil {
		return err
	}
	//nolint:wrapcheck // the store's errors are the contract's
	return st.Tx(ctx, func(ctx context.Context) error {
		if err := st.Projects().Guard(ctx); err != nil {
			return err //nolint:wrapcheck // preserve the shared guard failure
		}
		store := st.Settings()
		for _, w := range []struct {
			key string
			v   any
		}{
			{settings.SettingUserLockPolicy, model.UserLockPolicy{Enabled: p.LockEnabled, LoginAttempts: p.LoginAttempts}},
			{settings.SettingPasswordExpirationPolicy, expiration(p)},
			{settings.SettingPasswordEncryption, p.Encryption},
			{settings.SettingHideUnauthorizedResources, p.HideUnauthorizedResources},
		} {
			if err := store.Put(ctx, w.key, w.v); err != nil {
				return err //nolint:wrapcheck // a store error
			}
		}
		if !p.LockEnabled {
			// As SetLockPolicy: turning the policy off never strands a
			// locked user.
			return st.Users().Unlock(ctx) //nolint:wrapcheck // a store error
		}
		return nil
	})
}

func expiration(p accessapi.SecurityPolicy) model.PasswordExpirationPolicy {
	return model.PasswordExpirationPolicy{
		Enabled: p.ExpirationEnabled, MaxAgeDays: p.PasswordMaxAge, NotifyByEmail: p.NotifyByEmail,
	}
}

// refusal turns a Check function's refusal into the contract's, naming the
// descriptor's section beside the field the rule names. The Check functions
// refuse only with ErrInvalid.
func refusal(section string, err error) error {
	reason := strings.TrimPrefix(err.Error(), ErrInvalid.Error()+": ")
	return &accessapi.SecurityPolicyInvalid{Section: section, Reason: reason}
}
