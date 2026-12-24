package authn

import (
	"context"
	"errors"
	"fmt"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// errNoExternalPublication refuses Options with External or
// ExternalPasswords but without what publishing an external sign-in needs:
// the guarded transaction, and the group store that tells an administrator
// by group (XR-04).
var errNoExternalPublication = errors.New(
	"auth: Options.External and Options.ExternalPasswords need Options.Tx, Options.Guard and Options.Groups, " +
		"and Options.ExternalPasswords needs Options.External")

// ExternalLogin is an identity an external provider (SAML, OAuth, Crowd or
// HTTP SSO, access/core/federated) asserted, as the authenticator publishes
// it (docs/research/44-external-identity-sessions-mfa.md). A login carries
// what the provider asserted; Current answers what the provider's current
// settings say, and publication takes realm, auto-creation, profile and
// email rules from that answer, never from the login.
type ExternalLogin struct {
	// Proof binds the login to the user and to the provider and settings
	// revision it was asserted under. It becomes the principal's
	// PasswordRevision, so Current asks the provider again whether it still
	// names an enabled, unchanged provider (XR-13).
	Proof    [32]byte
	Provider accessapi.ExternalProvider
	// Subject is the provider's stable subject, or "" (XR-03).
	Subject string
	// Email is the address the provider asserted, or "".
	Email string
	// Known is whether the user was stored when the login was checked,
	// before the guarded transaction: a user deleted since is not created
	// again by this sign-in (XR-07).
	Known bool
	// AutoCreate, ProfileUpdatable, Realm and InternalEmail are the
	// provider's current settings, which Current answers.
	AutoCreate       bool
	ProfileUpdatable bool
	Realm            string
	// Designated is whether the provider is the one scim.sign_in_provider
	// names. Current answers it; only such a provider signs in a user SCIM
	// created who has never signed in (pending.go, P22 owner decision 47).
	Designated bool
	// InternalEmail is set for a provider whose email also refreshes an
	// internal user it signs in (SAML, XR-05); otherwise only users of the
	// provider's realm take its email.
	InternalEmail bool
	// Groups are the groups the provider asserted; nil when it read none, or
	// its settings do not sync groups, which leaves memberships as they are.
	Groups *ExternalGroups
}

// ExternalGroups are the group names a provider asserted, under a digest of
// the settings revision and the sorted names.
type ExternalGroups struct {
	Names    []string
	Revision [32]byte
}

// External is the providers' side of publication (federated.Logins). Every
// method reads local state only and joins the transaction ctx carries.
type External interface {
	// Current reports whether proof still names an enabled provider whose
	// settings have not changed since the login, with those settings; it
	// answers kernel.ErrBadCredentials when it does not.
	Current(ctx context.Context, name string, proof [32]byte) (ExternalLogin, error)
	// Enabled reports whether any provider is enabled.
	Enabled(ctx context.Context) (bool, error)
	// PublishGroups adds the stored user name to the asserted groups the
	// provider's current settings let it add (XR-06), when the settings the
	// groups were asserted under are still current; otherwise it changes
	// nothing.
	PublishGroups(ctx context.Context, provider accessapi.ExternalProvider, name string, groups ExternalGroups) error
	// BindSubject records subject as provider's stable subject for the
	// stored user name unless one is recorded, and answers
	// kernel.ErrBadCredentials when a different one is (XR-03).
	BindSubject(ctx context.Context, provider accessapi.ExternalProvider, name, subject string) error
}

// ExternalPasswords checks passwords against password-checking providers
// (Crowd, ruling R11), after the LDAP directories. Login answers
// ErrNoDirectory when no such provider is enabled, kernel.ErrBadCredentials
// when every provider refused, and any other error when none could answer.
// It does network I/O, so it is never called inside a transaction.
type ExternalPasswords interface {
	Login(ctx context.Context, name, password string) (ExternalLogin, error)
}

// externalEnabled reports whether an LDAP directory or a registered
// external provider could sign someone in, which keeps the internal
// password switch off (XR-08). A failed read answers false, as in
// directoryEnabled.
func (a *Authenticator) externalEnabled(ctx context.Context) bool {
	if a.directoryEnabled(ctx) {
		return true
	}
	if a.externalIDs == nil {
		return false
	}
	on, err := a.externalIDs.Enabled(ctx)
	return err == nil && on
}

// viaExternalPasswords asks the password-checking providers, after LDAP
// answered outcome, and combines the two as LDAP's connections combine:
// an acceptance wins, then a refusal, then a failure to answer.
func (a *Authenticator) viaExternalPasswords(
	ctx context.Context,
	name, password string,
	known bool,
	outcome directoryOutcome,
) (kernel.Principal, directoryOutcome, error) {
	if a.externalPasswords == nil {
		return kernel.Principal{}, outcome, nil
	}
	login, err := a.externalPasswords.Login(ctx, name, password)
	switch {
	case errors.Is(err, ErrNoDirectory):
		return kernel.Principal{}, outcome, nil
	case errors.Is(err, kernel.ErrBadCredentials):
		return kernel.Principal{}, directoryRefused, nil
	case err != nil:
		if outcome == noDirectory {
			outcome = directoryUnavailable
		}
		return kernel.Principal{}, outcome, nil
	}
	login.Known = login.Known || known
	p, err := a.PublishExternal(ctx, name, login)
	return p, directoryAccepted, err
}

// PublishExternal stores what an external sign-in changes, in one
// transaction under the administration guard every provider settings write
// holds. The provider is checked again there, so a provider disabled,
// changed or deleted after it answered publishes nothing. The caller has
// finished all I/O with the provider; nothing here contacts it.
//
// Linking is by folded name alone, never by email (XR-04): name signs in
// the stored user of that name, whose realm stays as it is, except that a
// stored administrator, directly or through a group, of a realm other than
// the provider's is refused. A refusal publishes nothing and counts toward
// neither the lock policy nor the suspension: no password was wrong
// (XR-10).
//
// A stored user SCIM created who has never signed in is linked only by the
// provider scim.sign_in_provider names, and that sign-in clears the mark
// here, in the transaction (pending.go, P22 owner decision 47). Any other
// provider is refused as above, with one warning logged once the
// transaction has returned.
func (a *Authenticator) PublishExternal(ctx context.Context, name string, login ExternalLogin) (kernel.Principal, error) {
	if a.externalIDs == nil {
		return kernel.Principal{}, kernel.ErrBadCredentials
	}
	name = model.FoldUsername(name)
	now := a.now()
	var p kernel.Principal
	err := a.tx.Tx(ctx, func(ctx context.Context) error {
		if err := a.guard(ctx); err != nil {
			return fmt.Errorf("auth: guard external sign-in: %w", err)
		}
		current, err := a.externalIDs.Current(ctx, name, login.Proof)
		if err != nil {
			return err //nolint:wrapcheck // kernel.ErrBadCredentials, or the store's error
		}
		u, transient, err := a.externalUser(ctx, name, login, current, now)
		if err != nil {
			return err
		}
		if login.Groups != nil && !transient {
			if err := a.externalIDs.PublishGroups(ctx, current.Provider, name, *login.Groups); err != nil {
				return err //nolint:wrapcheck // the store's errors, named by the provider
			}
			if u, err = a.users.Get(ctx, name); err != nil {
				return fmt.Errorf("auth: user %s: %w", name, err)
			}
		}
		if err := a.apiAllowed(ctx, u.Name); err != nil {
			return err
		}
		p = directoryPrincipal(u, login.Proof, transient)
		return nil
	})
	if err != nil {
		a.warnPending(ctx, err)
		return kernel.Principal{}, err //nolint:wrapcheck // the sentinels above, or wrapped store errors
	}
	a.suspended.forget(name)
	return p, nil
}

// externalUser is the user an external sign-in acts as, inside
// PublishExternal's transaction: the stored user of that name, linked and
// refreshed; or, on a first sign-in, a user stored in the provider's realm,
// or a transient one, which transient reports.
func (a *Authenticator) externalUser(
	ctx context.Context,
	name string,
	login, current ExternalLogin,
	now time.Time,
) (u model.User, transient bool, err error) {
	u, err = a.users.Get(ctx, name)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		if login.Known {
			// Deleted while the provider answered: an administrator's
			// delete is not undone by the sign-in it raced (XR-07).
			return model.User{}, false, kernel.ErrBadCredentials
		}
		return a.newExternalUser(ctx, name, login, current, now)
	case err != nil:
		return model.User{}, false, fmt.Errorf("auth: user %s: %w", name, err)
	case u.Status == model.UserLocked:
		return model.User{}, false, kernel.ErrAccountLocked
	case u.Status != "" && u.Status != model.UserEnabled:
		return model.User{}, false, kernel.ErrBadCredentials
	}
	if err := a.linkable(ctx, u, current.Realm); err != nil {
		return model.User{}, false, err
	}
	// Before the subject is bound: a refused provider must leave no row
	// that would later pass for the user's own (XR-03).
	if err := a.admitPending(ctx, &u, current.Provider.String(), current.Designated); err != nil {
		return model.User{}, false, err
	}
	if err := a.externalIDs.BindSubject(ctx, current.Provider, name, login.Subject); err != nil {
		return model.User{}, false, err //nolint:wrapcheck // kernel.ErrBadCredentials, or the store's error
	}
	if takesEmail(u, current) && login.Email != "" && login.Email != u.Email {
		u.Email = login.Email
		if err := a.users.Update(ctx, u); err != nil {
			return model.User{}, false, fmt.Errorf("auth: update external user %s: %w", name, err)
		}
	}
	if err := a.users.RecordLogin(ctx, name, now); err != nil {
		return model.User{}, false, fmt.Errorf("auth: record external sign-in %s: %w", name, err)
	}
	return u, false, nil
}

// newExternalUser is the user a first external sign-in introduces: stored
// in the provider's realm with no internal password, the asserted email,
// the provider's profile setting and the auto-join groups (XR-02); or, with
// auto-create off, a transient user in those groups that is never stored.
func (a *Authenticator) newExternalUser(
	ctx context.Context,
	name string,
	login, current ExternalLogin,
	now time.Time,
) (u model.User, transient bool, err error) {
	groups, err := a.TransientGroups(ctx)
	if err != nil {
		return model.User{}, false, err
	}
	if !current.AutoCreate {
		return model.User{Name: name, Groups: groups}, true, nil
	}
	u = model.User{
		Name: name, Email: login.Email, Realm: current.Realm, ProfileUpdatable: current.ProfileUpdatable,
		Status: model.UserEnabled, MFA: model.MFANone, Groups: groups, Created: now, LastLoggedIn: now,
	}
	if err := a.users.Create(ctx, u); err != nil {
		return model.User{}, false, fmt.Errorf("auth: create external user %s: %w", name, err)
	}
	if err := a.externalIDs.BindSubject(ctx, current.Provider, name, login.Subject); err != nil {
		return model.User{}, false, err //nolint:wrapcheck // the store's error
	}
	return u, false, nil
}

// takesEmail reports whether a sign-in through current refreshes u's
// email (XR-05): a user of the provider's realm does, and an internal user
// when the provider says so (SAML).
func takesEmail(u model.User, current ExternalLogin) bool {
	realm := realmOf(u)
	return realm == current.Realm || (current.InternalEmail && realm == model.RealmInternal)
}

// realmOf is u's realm, where "" is a user stored before realms were.
func realmOf(u model.User) string {
	if u.Realm == "" {
		return model.RealmInternal
	}
	return u.Realm
}

// linkable refuses an external sign-in, or its recheck, as a stored
// administrator of a realm other than realm, the provider's (XR-04,
// decisions 11 and 20): no IdP takes over a local, LDAP or other provider's
// administrator by asserting the name. Such a person signs in under another
// name.
func (a *Authenticator) linkable(ctx context.Context, u model.User, realm string) error {
	if realmOf(u) == realm {
		return nil
	}
	if u.Admin {
		return kernel.ErrBadCredentials
	}
	for _, name := range u.Groups {
		g, err := a.groups.Get(ctx, name)
		if errors.Is(err, kernel.ErrNotFound) {
			continue
		}
		if err != nil {
			return fmt.Errorf("auth: group %s: %w", name, err)
		}
		if g.AdminPrivileges {
			return kernel.ErrBadCredentials
		}
	}
	return nil
}

// currentExternalProof checks a password principal's revision against the
// external providers, once neither the internal password nor a directory
// accepts it: the provider must still be enabled and unchanged, an
// auto-create provider's user must still be stored, and a stored user must
// still be one the provider may sign in.
func (a *Authenticator) currentExternalProof(
	ctx context.Context,
	u model.User,
	found bool,
	name string,
	revision [32]byte,
) error {
	if a.externalIDs == nil {
		return kernel.ErrBadCredentials
	}
	current, err := a.externalIDs.Current(ctx, name, revision)
	if err != nil {
		return err //nolint:wrapcheck // kernel.ErrBadCredentials, or the store's error
	}
	if !found {
		if current.AutoCreate {
			// The provider stores its users, so this one was deleted since.
			return kernel.ErrBadCredentials
		}
		return nil
	}
	return a.linkable(ctx, u, current.Realm)
}
