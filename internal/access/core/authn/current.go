package authn

import (
	"context"
	"errors"
	"fmt"
	"maps"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// Current rechecks an authenticated request after a potentially slow remote read.
// It reads only local state, so publication can call it inside its transaction.
// No password or token value is retained, forwarded or verified a second time.
func (a *Authenticator) Current(
	ctx context.Context,
	p kernel.Principal,
	tokens port.TokenStore,
) (kernel.Principal, error) {
	if p.Registry != nil {
		return kernel.Principal{}, kernel.ErrBadCredentials
	}
	if p.Anonymous {
		on, err := a.AnonymousAllowed(ctx)
		if err != nil {
			return kernel.Principal{}, err
		}
		if !on {
			return kernel.Principal{}, kernel.ErrBadCredentials
		}
		return kernel.Anonymous, nil
	}
	if p.TokenID != "" {
		t, err := tokens.Get(ctx, p.TokenID)
		if err != nil {
			return kernel.Principal{}, fmt.Errorf("auth: current token: %w", err)
		}
		if t.Expired(a.now()) {
			return kernel.Principal{}, kernel.ErrBadCredentials
		}
		u, err := a.tokenUser(ctx, t, p.Name)
		if err != nil {
			return kernel.Principal{}, err
		}
		if t.Purpose == model.TokenPurposeEncryptedPassword {
			if err = a.currentPassword(ctx, u); err != nil {
				return kernel.Principal{}, err
			}
			policy, err := PasswordEncryption(ctx, a.settings)
			if err != nil {
				return kernel.Principal{}, err
			}
			if policy == accessapi.EncryptionUnsupported {
				return kernel.Principal{}, kernel.ErrBadCredentials
			}
			if a.mfa {
				return kernel.Principal{}, ErrMFARequired
			}
		}
		fresh := tokenPrincipal(u, t.Scope)
		fresh.TokenID, fresh.TokenExpires, fresh.Identity = t.ID, t.ExpiresAt, t.Identity
		fresh.TokenProject, fresh.ProjectIncarnations = t.ProjectKey, maps.Clone(t.ProjectIncarnations)
		return fresh, nil
	}
	if !p.Password {
		return kernel.Principal{}, kernel.ErrBadCredentials
	}
	name := model.FoldUsername(p.Name)
	u, err := a.users.Get(ctx, name)
	found := err == nil
	if err != nil && (!errors.Is(err, kernel.ErrNotFound) || (a.directory == nil && a.externalIDs == nil)) {
		return kernel.Principal{}, fmt.Errorf("auth: current user: %w", err)
	}
	if found && u.Status != "" && u.Status != model.UserEnabled {
		return kernel.Principal{}, kernel.ErrBadCredentials
	}
	// currentPasswordProof applies the internal password switch to an
	// internal password's proof; a directory login outlives the switch, as
	// its login does.
	directory, err := a.currentPasswordProof(ctx, u, found, name, p.PasswordRevision)
	if err != nil {
		return kernel.Principal{}, err
	}
	if directory {
		// A directory login or an external sign-in has no internal
		// password to expire.
		if !found {
			if u, err = a.transientUser(ctx, name); err != nil {
				return kernel.Principal{}, err
			}
		}
		if err := a.apiAllowed(ctx, u.Name); err != nil {
			return kernel.Principal{}, err
		}
		return directoryPrincipal(u, p.PasswordRevision, !found), nil
	}
	if err = a.currentPassword(ctx, u); err != nil {
		return kernel.Principal{}, err
	}
	if err := a.apiAllowed(ctx, u.Name); err != nil {
		return kernel.Principal{}, err
	}
	return principalOf(u), nil
}

// Publication needs current policy, not the login hot path's short policy cache.
// An encrypted password stands for the internal password, so the internal
// password switch governs it too.
func (a *Authenticator) currentPassword(ctx context.Context, u model.User) error {
	if len(u.PasswordHash) == 0 || u.InternalPasswordDisabled {
		return kernel.ErrBadCredentials
	}
	on, err := a.internalPasswordsOn(ctx)
	if err != nil {
		return err
	}
	if !on {
		return kernel.ErrBadCredentials
	}
	expiry, err := ExpirationPolicy(ctx, a.settings)
	if err != nil {
		return err
	}
	if PasswordExpired(u, expiry, a.now()) {
		return kernel.ErrPasswordExpired
	}
	return nil
}
