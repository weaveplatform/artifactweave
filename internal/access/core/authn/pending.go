package authn

import (
	"context"
	"errors"
	"fmt"

	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// providerLDAP names the LDAP directories where a provider is named: they
// are no external provider, so they have no kind:name. It is the
// scim.sign_in_provider value that designates them.
const providerLDAP = "ldap"

// pendingRefusalMessage is the warning's message, which operators search
// their logs for and docs/research/45-scim-provisioning.md (SR-32) prints.
const pendingRefusalMessage = "provisioned user refused before first sign-in"

// pendingSignInError refuses a sign-in as a user SCIM created who has never
// signed in, by a provider other than the designated one (P22 owner
// decision 47). It unwraps to kernel.ErrBadCredentials, so every caller
// answers it as any refused sign-in and nothing tells the browser that the
// name is provisioned (research 44, XR-10); the fields are for the log.
type pendingSignInError struct {
	// user is the folded user name; provider is kind:name of the external
	// provider that asked, or providerLDAP.
	user, provider string
}

func (e *pendingSignInError) Error() string {
	return fmt.Sprintf("auth: provisioned user %s has not signed in and %s is not its sign-in provider: %s",
		e.user, e.provider, kernel.ErrBadCredentials)
}

func (e *pendingSignInError) Unwrap() error { return kernel.ErrBadCredentials }

// admitPending is the first-sign-in gate, inside the guarded transaction
// that publishes a sign-in as the stored, enabled user u through provider.
// A user who is not pending passes untouched. A pending one passes only
// when designated, and its mark is cleared in the same transaction, so a
// publication that fails afterwards leaves it pending. Only the stored mark
// decides: not the realm, the missing password hash or the last login,
// which other writers set.
func (a *Authenticator) admitPending(ctx context.Context, u *model.User, provider string, designated bool) error {
	if !u.SignInPending {
		return nil
	}
	if !designated {
		return &pendingSignInError{user: u.Name, provider: provider}
	}
	u.SignInPending = false
	if err := a.users.Update(ctx, *u); err != nil {
		return fmt.Errorf("auth: record first sign-in of %s: %w", u.Name, err)
	}
	return nil
}

// warnPending logs one warning for a sign-in err refused at admitPending.
// It is called only after the publishing transaction has returned: a line
// written inside it would be repeated by a retried transaction and could
// describe a refusal that never stood. The line holds the user name, the
// provider and the configured setting, and never the assertion's subject or
// email.
func (a *Authenticator) warnPending(ctx context.Context, err error) {
	var refused *pendingSignInError
	if !errors.As(err, &refused) {
		return
	}
	a.log.WarnContext(ctx, pendingRefusalMessage,
		"user", refused.user, "provider", refused.provider, "designated", a.signInProvider)
}
