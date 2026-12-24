package authn

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// ErrNoDirectory reports that no external directory is enabled, so a
// password can only be checked against the internal one.
var ErrNoDirectory = errors.New("auth: no external directory is enabled")

// errNoPublication refuses Options with a Directory but without the guarded
// transaction its logins are published in.
var errNoPublication = errors.New("auth: Options.Directory needs Options.Tx and Options.Guard")

// DirectoryLogin is a password an external directory (LDAP, access/core/ldap)
// accepted, as the authenticator publishes it.
type DirectoryLogin struct {
	// Proof binds the login to the user and to the connection and revision
	// that accepted it. It becomes the principal's PasswordRevision, so
	// Current, RestoreDownload and CurrentRegistry ask the directory again
	// whether it still names an enabled, unchanged connection, and never
	// keep the password.
	Proof [32]byte
	// Email is the address the directory holds for the user, or "".
	Email string
	// AutoCreate stores a user on first login; otherwise the user acts as a
	// transient user in the auto-join groups.
	AutoCreate bool
	// ProfileUpdatable is the stored user's profile_updatable when the login
	// creates it.
	ProfileUpdatable bool
	// Fresh marks a login the directory answered now, rather than one the
	// directory client remembered: only a fresh login writes the last login
	// time and the email.
	Fresh bool
	// Groups are the directory groups a fresh login read for the user, which
	// its publication makes the user's LDAP memberships; nil when the login
	// was remembered or the groups could not be read, which leaves them as
	// they are.
	Groups *DirectoryGroups
}

// DirectoryGroups are the local names of the directory groups a login read,
// under the revision of the group settings it read them through.
type DirectoryGroups struct {
	Names    []string
	Revision [32]byte
}

// Directory checks passwords against the external directories.
type Directory interface {
	// Login checks name and password against every enabled directory. It
	// answers ErrNoDirectory when none is enabled, kernel.ErrBadCredentials
	// when every directory refused them, and any other error when no
	// directory could be asked. It does directory I/O, so it is never called
	// inside a transaction.
	Login(ctx context.Context, name, password string) (DirectoryLogin, error)
	// Current reports whether proof still names an enabled connection whose
	// settings have not changed since the login, with those settings; it
	// answers kernel.ErrBadCredentials when it does not. It reads local
	// state only and joins the transaction ctx carries.
	Current(ctx context.Context, name string, proof [32]byte) (DirectoryLogin, error)
	// Enabled reports whether any directory is enabled. It reads local
	// state only.
	Enabled(ctx context.Context) (bool, error)
	// PublishGroups makes groups the stored user name's memberships in the
	// directory's groups, in the transaction ctx carries, when the group
	// settings they were read under are still current; otherwise it changes
	// nothing, and the next fresh login reads them again. It reads local
	// state only.
	PublishGroups(ctx context.Context, name string, groups DirectoryGroups) error
}

// directoryEnabled reports whether a directory could accept a password. A
// failed read answers false: the login then gets the internal password
// switch's refusal rather than an attempt nothing could answer.
func (a *Authenticator) directoryEnabled(ctx context.Context) bool {
	if a.directory == nil {
		return false
	}
	on, err := a.directory.Enabled(ctx)
	return err == nil && on
}

// directoryOutcome is what asking the directories decided.
type directoryOutcome int

const (
	// noDirectory: none is enabled; the internal answer stands.
	noDirectory directoryOutcome = iota
	// directoryRefused: every directory refused the password, a failed
	// login that counts toward the lock policy.
	directoryRefused
	// directoryUnavailable: no directory could answer; the login is refused
	// without counting, so a directory outage locks nobody out.
	directoryUnavailable
	// directoryAccepted: a directory accepted it and the login is published.
	directoryAccepted
)

// viaDirectory asks the directories about name and password outside any
// transaction, then publishes an accepted login. A refusal that publication
// finds (a changed connection, a disabled user) answers with its error and
// directoryAccepted, since the directory itself did accept the password.
// When no directory accepts it, the password-checking providers are asked
// next (viaExternalPasswords, ruling R11); known is whether the user was
// stored before either was asked.
func (a *Authenticator) viaDirectory(
	ctx context.Context,
	name, password string,
	now time.Time,
	known bool,
) (kernel.Principal, directoryOutcome, error) {
	outcome := noDirectory
	if a.directory != nil {
		login, err := a.directory.Login(ctx, name, password)
		switch {
		case errors.Is(err, ErrNoDirectory):
		case errors.Is(err, kernel.ErrBadCredentials):
			outcome = directoryRefused
		case err != nil:
			outcome = directoryUnavailable
		default:
			p, err := a.publish(ctx, name, login, now)
			if err != nil {
				a.warnPending(ctx, err)
			}
			return p, directoryAccepted, err
		}
	}
	return a.viaExternalPasswords(ctx, name, password, known, outcome)
}

// publish stores what a directory login changes, in one transaction under
// the administration guard that every connection write holds: the
// connection is checked again there, so a connection disabled, deleted or
// changed while the directory answered publishes nothing.
//
// A stored user SCIM created who has never signed in is published only
// while scim.sign_in_provider names ldap (Options.ProvisionedViaDirectory),
// which clears the mark here; otherwise it is refused, counting no failed
// login, and viaDirectory logs the warning (pending.go).
func (a *Authenticator) publish(
	ctx context.Context,
	name string,
	login DirectoryLogin,
	now time.Time,
) (kernel.Principal, error) {
	var p kernel.Principal
	err := a.tx.Tx(ctx, func(ctx context.Context) error {
		if err := a.guard(ctx); err != nil {
			return fmt.Errorf("auth: guard directory login: %w", err)
		}
		current, err := a.directory.Current(ctx, name, login.Proof)
		if err != nil {
			return err //nolint:wrapcheck // kernel.ErrBadCredentials, or the store's error
		}
		u, err := a.users.Get(ctx, name)
		transient := false
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			u, transient, err = a.directoryUser(ctx, name, login, current, now)
			if err != nil {
				return err
			}
		case err != nil:
			return fmt.Errorf("auth: user %s: %w", name, err)
		case u.Status == model.UserLocked:
			return kernel.ErrAccountLocked
		case u.Status != "" && u.Status != model.UserEnabled:
			return kernel.ErrBadCredentials
		default:
			// A remembered login is gated as a fresh one is: the directory
			// client's memory of a password proves nothing about who SCIM
			// provisioned.
			if err := a.admitPending(ctx, &u, providerLDAP, a.provisionedViaDirectory); err != nil {
				return err
			}
			if login.Fresh {
				if err := a.refreshDirectoryUser(ctx, u, login, now); err != nil {
					return err
				}
			}
		}
		if login.Groups != nil && !transient {
			if u, err = a.publishGroups(ctx, u, *login.Groups); err != nil {
				return err
			}
		}
		if err := a.apiAllowed(ctx, u.Name); err != nil {
			return err
		}
		p = directoryPrincipal(u, login.Proof, transient)
		return nil
	})
	if err != nil {
		return kernel.Principal{}, err //nolint:wrapcheck // the sentinels above, or wrapped store errors
	}
	a.suspended.forget(name)
	return p, nil
}

// publishGroups publishes a fresh login's directory groups and returns the
// user as it now stands, so the request the login authenticates already
// acts through the memberships it published.
func (a *Authenticator) publishGroups(ctx context.Context, u model.User, groups DirectoryGroups) (model.User, error) {
	name := u.Name
	if err := a.directory.PublishGroups(ctx, name, groups); err != nil {
		return model.User{}, err //nolint:wrapcheck // the store's errors, named by the directory
	}
	u, err := a.users.Get(ctx, name)
	if err != nil {
		return model.User{}, fmt.Errorf("auth: user %s: %w", name, err)
	}
	return u, nil
}

// directoryUser is the user a first directory login introduces: stored in
// the ldap realm, with no internal password, the directory's email, the
// connection's profile setting and the auto-join groups, as JFrog's "Auto
// Create System Users" does; or, with auto-create off, a transient user in
// those groups that is never stored, which transient reports.
func (a *Authenticator) directoryUser(
	ctx context.Context,
	name string,
	login, current DirectoryLogin,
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
		Name: name, Email: login.Email, Realm: model.RealmLDAP, ProfileUpdatable: current.ProfileUpdatable,
		Status: model.UserEnabled, MFA: model.MFANone, Groups: groups, Created: now, LastLoggedIn: now,
	}
	if err := a.users.Create(ctx, u); err != nil {
		return model.User{}, false, fmt.Errorf("auth: create directory user %s: %w", name, err)
	}
	return u, false, nil
}

// refreshDirectoryUser records a fresh directory login and, for a user the
// directory created, takes the email the directory now holds. An internal
// user who logs in through the directory keeps the email set here.
func (a *Authenticator) refreshDirectoryUser(
	ctx context.Context,
	u model.User,
	login DirectoryLogin,
	now time.Time,
) error {
	if u.Realm == model.RealmLDAP && login.Email != "" && login.Email != u.Email {
		u.Email = login.Email
		if err := a.users.Update(ctx, u); err != nil {
			return fmt.Errorf("auth: update directory user %s: %w", u.Name, err)
		}
	}
	if err := a.users.RecordLogin(ctx, u.Name, now); err != nil {
		return fmt.Errorf("auth: record directory login %s: %w", u.Name, err)
	}
	return nil
}

// directoryPrincipal is the principal of a directory login: a password
// principal whose PasswordRevision is the login's proof. A transient one
// names no stored user, which the authorizer then resolves to the auto-join
// groups (kernel.IdentityTransient).
func directoryPrincipal(u model.User, proof [32]byte, transient bool) kernel.Principal {
	p := kernel.Principal{
		Name: u.Name, Admin: u.Admin, Groups: slices.Clone(u.Groups), Password: true, PasswordRevision: proof,
		Realm: u.Realm,
	}
	if transient {
		p.Identity = kernel.IdentityTransient
	}
	return p
}

// currentPasswordProof checks a password principal's revision against the
// stored user: the internal password's hash, or else a directory login's
// proof, or else an external provider's (currentExternalProof). found is
// false for a name no user is stored under, which only a directory login or
// an external sign-in of a transient user can explain. directory reports
// a directory's or a provider's proof; it is meaningful only without an
// error.
func (a *Authenticator) currentPasswordProof(
	ctx context.Context,
	u model.User,
	found bool,
	name string,
	revision [32]byte,
) (directory bool, err error) {
	if found && sha256.Sum256(u.PasswordHash) == revision {
		// The internal password proved it, which the switch governs; a
		// directory's proof below does not depend on it.
		on, err := a.internalPasswordsOn(ctx)
		if err != nil {
			return false, err
		}
		if !on {
			return false, kernel.ErrBadCredentials
		}
		return false, nil
	}
	if found && u.SignInPending {
		// A pending user has never signed in, so no directory's or
		// provider's proof was issued for it: this one belongs to a
		// sign-in under the same name from before SCIM created the user (a
		// transient user, or one deleted since). Accepting it would let a
		// provider that is not the designated one act as the provisioned
		// user without ever passing the gate.
		return false, kernel.ErrBadCredentials
	}
	if a.directory == nil {
		return true, a.currentExternalProof(ctx, u, found, name, revision)
	}
	current, err := a.directory.Current(ctx, name, revision)
	if errors.Is(err, kernel.ErrBadCredentials) {
		// Not a directory's proof; it may be an external provider's.
		return true, a.currentExternalProof(ctx, u, found, name, revision)
	}
	if err != nil {
		return false, err //nolint:wrapcheck // the store's error
	}
	if !found && current.AutoCreate {
		// The connection stores its users, so this one was deleted since.
		return false, kernel.ErrBadCredentials
	}
	return true, nil
}
