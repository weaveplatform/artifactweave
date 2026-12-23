package access

import (
	"context"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	identitycore "github.com/weaveplatform/artifactweave/internal/access/core/identity"
)

var _ accessapi.SecurityPolicies = securityPolicies{}

// securityPolicies binds the descriptor's baseline security policy to the
// settings the Artifactory and Access REST APIs write, checked by the same
// identity rules, so every surface accepts, stores and enforces one policy.
type securityPolicies struct {
	st Store
	// a is this instance's authenticator, whose policy cache Forget drops;
	// nil when the binding was made before any authenticator, as config
	// apply and the bootstrap descriptor make it.
	a *authn.Authenticator
}

func (b securityPolicies) Current(ctx context.Context) (accessapi.SecurityPolicy, error) {
	store := b.st.Settings()
	lock, err := authn.LockPolicy(ctx, store)
	if err != nil {
		return accessapi.SecurityPolicy{}, err //nolint:wrapcheck // already wrapped
	}
	expiry, err := authn.ExpirationPolicy(ctx, store)
	if err != nil {
		return accessapi.SecurityPolicy{}, err //nolint:wrapcheck // already wrapped
	}
	encryption, err := authn.PasswordEncryption(ctx, store)
	if err != nil {
		return accessapi.SecurityPolicy{}, err //nolint:wrapcheck // already wrapped
	}
	hide, err := authn.HideUnauthorizedResources(ctx, store)
	if err != nil {
		return accessapi.SecurityPolicy{}, err //nolint:wrapcheck // already wrapped
	}
	return accessapi.SecurityPolicy{
		LockEnabled: lock.Enabled, LoginAttempts: lock.LoginAttempts,
		ExpirationEnabled: expiry.Enabled, PasswordMaxAge: expiry.MaxAgeDays, NotifyByEmail: expiry.NotifyByEmail,
		Encryption: encryption, HideUnauthorizedResources: hide,
	}, nil
}

func (b securityPolicies) HidesUnauthorized(ctx context.Context) (bool, error) {
	return authn.HideUnauthorizedResources(ctx, b.st.Settings()) //nolint:wrapcheck // already wrapped
}

func (b securityPolicies) Check(p accessapi.SecurityPolicy) (accessapi.SecurityPolicy, error) {
	return identitycore.CheckSecurityPolicy(p) //nolint:wrapcheck // the contract's refusal
}

func (b securityPolicies) Set(ctx context.Context, p accessapi.SecurityPolicy) error {
	return identitycore.SetSecurityPolicy(ctx, b.st, p) //nolint:wrapcheck // the store's errors are the contract's
}

func (b securityPolicies) Forget() {
	if b.a != nil {
		b.a.ForgetPolicies()
	}
}
