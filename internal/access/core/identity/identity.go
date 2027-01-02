package identity

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/authn"
	"github.com/weaveplatform/artifactweave/internal/access/core/login"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/access/core/project"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/settings"
)

// ErrInvalid reports a request the caller must change: a missing or
// mismatched field, an unknown group or member, or a change to a protected
// principal. Handlers answer it 400 with the message after the sentinel,
// which the service words itself so that it is the same on every store.
var ErrInvalid = errors.New("identity: invalid")

// ErrProtected marks the ErrInvalid errors that refuse a change to a
// built-in principal. The legacy API answers them 400 like any ErrInvalid;
// Access v2 documents 403 for deleting a built-in user.
var ErrProtected = errors.New("identity: protected")

// ErrExists answers a create-only call for a name already taken (409).
var ErrExists = errors.New("identity: already exists")

// Store is what the identity service reads and writes: the access module's
// stores, of which it uses the user, group, permission and token stores,
// their unit of work (port.Store's Tx), and the settings that hold the
// account policies. The application passes its composite store, which
// satisfies it.
type Store interface {
	login.Store
	port.Store
	// Settings returns the settings store, which holds the user lock,
	// password expiration and password policies. Its calls join the
	// transaction the context carries.
	Settings() settings.SettingsStore
}

// Service manages users, groups and the account policies.
type Service struct {
	// Store holds the users, groups and policies. Every change runs in one
	// Tx of Store, and the calls it makes join it through the context.
	Store Store
	// Hash is the password hash cost; the zero value is production's.
	Hash authn.HashParams
	// Now supplies the time; nil means time.Now.
	Now func() time.Time
	// EndSessions, when set, ends the browser sessions and approvals of a
	// user that SetUserActive disabled or DeleteUser deleted, once the
	// outermost transaction of that write has committed and never for a
	// write that rolled back. nil ends none, as with native login off.
	EndSessions func(user string)
}

func (s *Service) now() time.Time {
	if s.Now == nil {
		return time.Now().UTC()
	}
	return s.Now()
}

// tx runs fn in one transaction. The wrap keeps fn's error for errors.Is.
func (s *Service) tx(ctx context.Context, fn func(ctx context.Context) error) error {
	if err := s.Store.Tx(ctx, func(ctx context.Context) error {
		if err := s.Store.Projects().Guard(ctx); err != nil {
			return fmt.Errorf("guard current identity authority: %w", err)
		}
		return fn(ctx)
	}); err != nil {
		return fmt.Errorf("identity: %w", err)
	}
	return nil
}

func invalidf(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

// validName refuses names that cannot appear in a path segment or a token
// subject (jfac@<id>/users/<name>).
func validName(kind, name string) error {
	if name == "" || strings.ContainsAny(name, "/\\") || strings.TrimSpace(name) != name {
		return invalidf("%s name %q is not valid", kind, name)
	}
	return nil
}

// --- Users -----------------------------------------------------------------

// UserPatch holds the fields an update changes; nil leaves a field as it is.
type UserPatch struct {
	Email                    *string
	Password                 *string
	Admin                    *bool
	ProfileUpdatable         *bool
	DisableUIAccess          *bool
	InternalPasswordDisabled *bool
	Groups                   *[]string
	PolicyViewer             *bool
	PolicyManager            *bool
	WatchManager             *bool
	ReportsManager           *bool
	// The flags only Access v2 sets; the legacy API leaves them nil.
	ResourcesManager *bool
	ManageWebhook    *bool
	PlatformAuditor  *bool
	// ExternalID only SCIM sets.
	ExternalID *string
}

// PutUser creates u, or replaces every field an existing user's document
// carries, and reports whether it created it. password is the clear-text
// password, required unless u.InternalPasswordDisabled. A new user also
// joins every auto-join group. u.Name is folded (model.FoldUsername), so the
// legacy PUT of Dan creates or replaces dan.
func (s *Service) PutUser(ctx context.Context, u model.User, password string) (bool, error) {
	u.Name = model.FoldUsername(u.Name)
	if err := validName("user", u.Name); err != nil {
		return false, err
	}
	if u.Email == "" {
		return false, invalidf("email is required")
	}
	if password == "" && !u.InternalPasswordDisabled {
		return false, invalidf("password is required unless internalPasswordDisabled is true")
	}
	var created bool
	err := s.tx(ctx, func(ctx context.Context) error {
		old, err := s.Store.Users().Get(ctx, u.Name)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			created = true
		case err != nil:
			return err //nolint:wrapcheck // a store error, mapped by the handler
		}
		now := s.now()
		next := u
		next.Realm = model.RealmInternal
		if created {
			if next, err = s.newUser(ctx, u, now); err != nil {
				return err
			}
		} else {
			// Server-owned state survives a replacement.
			next.Status, next.Created, next.LastLoggedIn = old.Status, old.Created, old.LastLoggedIn
			// A Terraform artifactory_user apply replaces the user; resetting
			// the recorded MFA status here would quietly change it.
			next.MFA = old.MFA
			// A replacement is no sign-in and no provisioning: it neither
			// releases a user SCIM created to every provider nor marks
			// another one (P22 owner decisions 47 and 54).
			next.SignInPending = old.SignInPending
			// The document has no such field, so a replacement through it
			// must not take the provisioning client's key away.
			next.ExternalID = old.ExternalID
			next.FailedLogins = old.FailedLogins
			next.PasswordHash, next.PasswordChanged = old.PasswordHash, old.PasswordChanged
			next.PasswordExpired = old.PasswordExpired
			next.Roles.ResourcesManager, next.Roles.ManageWebhook = old.Roles.ResourcesManager, old.Roles.ManageWebhook
			next.Roles.PlatformAuditor = old.Roles.PlatformAuditor
			if err := s.keepAnAdmin(ctx, old, next); err != nil {
				return err
			}
		}
		if err := s.setPassword(ctx, &next, password, now, true); err != nil {
			return err
		}
		if err := s.requireGroups(ctx, next.Groups); err != nil {
			return err
		}
		if created {
			return s.Store.Users().Create(ctx, next) //nolint:wrapcheck // a store error
		}
		return s.Store.Users().Update(ctx, next) //nolint:wrapcheck // a store error
	})
	return created, err
}

// CreateUser creates u with password, as PutUser does for a new name, and
// answers ErrExists when the name is taken instead of replacing the user.
// u.Name is folded, so Bob beside bob is taken.
func (s *Service) CreateUser(ctx context.Context, u model.User, password string) error {
	u.Name = model.FoldUsername(u.Name)
	if err := validName("user", u.Name); err != nil {
		return err
	}
	if u.Email == "" {
		return invalidf("email is required")
	}
	if password == "" && !u.InternalPasswordDisabled {
		return invalidf("password is required unless internal_password_disabled is true")
	}
	return s.create(ctx, u, password)
}

// ProvisionUser creates u as CreateUser does, without a password and with
// the internal password disabled, and accepts a user without an email:
// Artifactory stores one a SCIM client sends without an address (captured on
// JFrog 7.184.0). It is apart from CreateUser so that the user routes, which
// share that, go on requiring an email.
func (s *Service) ProvisionUser(ctx context.Context, u model.User) error {
	u.Name = model.FoldUsername(u.Name)
	if err := validName("user", u.Name); err != nil {
		return err
	}
	u.PasswordHash, u.InternalPasswordDisabled = nil, true
	return s.create(ctx, u, "")
}

// create stores u, whose name is folded and whose fields the caller has
// checked, as a new user.
func (s *Service) create(ctx context.Context, u model.User, password string) error {
	return s.tx(ctx, func(ctx context.Context) error {
		now := s.now()
		next, err := s.newUser(ctx, u, now)
		if err != nil {
			return err
		}
		if err := s.setPassword(ctx, &next, password, now, false); err != nil {
			return err
		}
		if err := s.requireGroups(ctx, next.Groups); err != nil {
			return err
		}
		err = s.Store.Users().Create(ctx, next)
		if errors.Is(err, kernel.ErrConflict) {
			return fmt.Errorf("%w: user %q", ErrExists, u.Name)
		}
		return err //nolint:wrapcheck // a store error
	})
}

// newUser is u as first stored: an enabled internal user that also joins
// every auto-join group.
func (s *Service) newUser(ctx context.Context, u model.User, now time.Time) (model.User, error) {
	next := u
	next.Realm, next.MFA = model.RealmInternal, model.MFANone
	next.Status, next.Created = model.UserEnabled, now
	auto, err := s.Store.Groups().AutoJoin(ctx)
	if err != nil {
		return next, err //nolint:wrapcheck // a store error
	}
	next.Groups = sortedUnique(append(slices.Clone(u.Groups), auto...))
	return next, nil
}

// PatchUser changes the fields p carries; Groups, when present, replaces
// the membership.
func (s *Service) PatchUser(ctx context.Context, name string, p UserPatch) error {
	return s.tx(ctx, func(ctx context.Context) error {
		old, err := s.Store.Users().Get(ctx, model.FoldUsername(name))
		if err != nil {
			return err //nolint:wrapcheck // ErrNotFound is the handler's 404
		}
		next := old
		set(&next.Email, p.Email)
		set(&next.Admin, p.Admin)
		set(&next.ProfileUpdatable, p.ProfileUpdatable)
		set(&next.DisableUIAccess, p.DisableUIAccess)
		set(&next.InternalPasswordDisabled, p.InternalPasswordDisabled)
		set(&next.Roles.PolicyViewer, p.PolicyViewer)
		set(&next.Roles.PolicyManager, p.PolicyManager)
		set(&next.Roles.WatchManager, p.WatchManager)
		set(&next.Roles.ReportsManager, p.ReportsManager)
		set(&next.Roles.ResourcesManager, p.ResourcesManager)
		set(&next.Roles.ManageWebhook, p.ManageWebhook)
		set(&next.Roles.PlatformAuditor, p.PlatformAuditor)
		set(&next.ExternalID, p.ExternalID)
		if p.Groups != nil {
			next.Groups = slices.Clone(*p.Groups)
		}
		// Only an update that sets the email must set a real one: the seeded
		// admin has none, and an update of its other fields must work.
		if p.Email != nil && *p.Email == "" {
			return invalidf("email cannot be empty")
		}
		if err := s.keepAnAdmin(ctx, old, next); err != nil {
			return err
		}
		if p.Password != nil {
			if *p.Password == "" {
				return invalidf("password cannot be empty")
			}
			if err := s.setPassword(ctx, &next, *p.Password, s.now(), true); err != nil {
				return err
			}
		}
		if p.Groups != nil {
			if err := s.requireGroups(ctx, next.Groups); err != nil {
				return err
			}
		}
		return s.Store.Users().Update(ctx, next) //nolint:wrapcheck // a store error
	})
}

// SetUserActive stores a user as disabled or enables a disabled one, and
// reports whether the stored status changed (owner decision 50, research 45
// SR-07):
//
//   - active false: an enabled, invited or locked user becomes disabled; a
//     disabled user stays as it is.
//   - active true: a disabled user becomes enabled; an enabled, invited or
//     locked user stays as it is. It never unlocks: Unlock does.
//
// Nothing is written when the status does not change, so a repeated request
// is told from a real transition by changed. A built-in user is refused with
// ErrProtected for any caller. Who else may be disabled is the caller's rule:
// SCIM refuses administrators before it calls (owner decision 41), so the
// last-administrator check of the other writes is not made here.
//
// This is the single place a status changes between enabled and disabled. In
// P22 only SCIM calls it, so a disabled user is re-enabled only through SCIM,
// by a provisioning token or an administrator's credential: the Access and
// the legacy user APIs carry no status field. On the transition to disabled
// it deletes the user's tokens in the same transaction and queues
// EndSessions for the commit (research 45, "Deactivation, deletion and
// membership change"). No event is staged here: the user store does that
// from what it is told to write (owner decision 51).
//
// A caller may already hold a transaction, which this call then joins: its
// nil return does not mean the write has committed. Work that must follow
// the commit is queued with s.Store.AfterCommit(ctx, fn) from inside the
// transaction, never run after this method returns.
func (s *Service) SetUserActive(ctx context.Context, name string, active bool) (changed bool, err error) {
	name = model.FoldUsername(name)
	err = s.tx(ctx, func(ctx context.Context) error {
		u, err := s.Store.Users().Get(ctx, name)
		if err != nil {
			return err //nolint:wrapcheck // ErrNotFound is the handler's 404
		}
		if accessapi.BuiltinUser(u.Name) {
			return fmt.Errorf("%w: %w: the built-in user %q keeps its status", ErrInvalid, ErrProtected, u.Name)
		}
		// Each direction has exactly one transition: any status but disabled
		// to disabled, and disabled to enabled.
		if active == (u.Status != model.UserDisabled) {
			return nil
		}
		u.Status = model.UserDisabled
		if active {
			u.Status = model.UserEnabled
		} else {
			// Only on the transition: a repeated deactivation finds no
			// token of its own to delete, and a token an administrator
			// minted for the disabled user since then is the
			// administrator's decision. Nothing is kept aside, so
			// enabling the user again restores none (P22 ruling R5).
			if err := s.revokeTokens(ctx, name); err != nil {
				return err
			}
			s.endSessions(ctx, name)
		}
		changed = true
		return s.Store.Users().Update(ctx, u) //nolint:wrapcheck // a store error
	})
	if err != nil {
		return false, err
	}
	return changed, nil
}

// setPassword hashes password into u, unless it is empty, restarts the
// password's age and revokes u's encrypted password, which stood for the
// old one. Every way of setting a password comes through here, so none
// leaves the old encrypted password working. The password must satisfy the
// password policy. With keepSame, the current password sent back is no
// change, passes unchecked and keeps its encrypted password: Terraform's
// artifactory_user resends the password on every update, and
// not_match_old, on by default, would refuse every one (decision 0005). The
// password change endpoint passes false, so there it is a reuse.
func (s *Service) setPassword(
	ctx context.Context,
	u *model.User,
	password string,
	now time.Time,
	keepSame bool,
) error {
	if password == "" {
		return nil
	}
	if keepSame && len(u.PasswordHash) > 0 {
		if same, err := authn.CheckPassword(u.PasswordHash, password); err == nil && same {
			return nil
		}
	}
	if err := s.checkPolicy(ctx, *u, password); err != nil {
		return err
	}
	hash, err := authn.HashPasswordWith(s.Hash, password)
	if err != nil {
		return fmt.Errorf("identity: hash password: %w", err)
	}
	u.PasswordHash, u.PasswordChanged, u.PasswordExpired = hash, now, false
	return s.revokeEncryptedPasswords(ctx, u.Name)
}

// keepAnAdmin refuses demoting the last administrator: without one, nothing
// could manage the instance again.
func (s *Service) keepAnAdmin(ctx context.Context, old, next model.User) error {
	if !old.Admin || next.Admin {
		return nil
	}
	admins, err := s.admins(ctx)
	if err != nil {
		return err
	}
	if len(admins) == 1 && admins[0] == old.Name {
		return invalidf("user %q is the last administrator", old.Name)
	}
	return nil
}

func (s *Service) admins(ctx context.Context) ([]string, error) {
	users, err := s.Users(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, u := range users {
		if u.Admin {
			out = append(out, u.Name)
		}
	}
	return out, nil
}

// DeleteUser removes a user, its group/project memberships and its tokens. The
// seeded admin and anonymous users and the last administrator stay, in
// whatever case the request spells them.
func (s *Service) DeleteUser(ctx context.Context, name string) error {
	name = model.FoldUsername(name)
	if accessapi.BuiltinUser(name) {
		return fmt.Errorf(
			"%w: %w: the built-in user %q cannot be deleted",
			ErrInvalid,
			ErrProtected,
			name,
		)
	}
	return s.tx(ctx, func(ctx context.Context) error {
		if err := (project.Service{Store: s.Store}).RemovePrincipalMemberships(ctx, model.PrincipalUser, name); err != nil {
			return fmt.Errorf("project assignments: %w", err)
		}
		u, err := s.Store.Users().Get(ctx, name)
		if err != nil {
			return err //nolint:wrapcheck // ErrNotFound is the handler's 404
		}
		if err := s.keepAnAdmin(ctx, u, model.User{}); err != nil {
			return err
		}
		if err := s.revokeTokens(ctx, name); err != nil {
			return err
		}
		s.endSessions(ctx, name)
		return s.Store.Users().Delete(ctx, name) //nolint:wrapcheck // a store error
	})
}

// endSessions queues EndSessions for name until the outermost transaction
// ctx carries has committed (P22 ruling R15). It is called from inside
// Service.tx and never after it returns: a caller such as SCIM opens the
// transaction first, so tx returning nil is not the commit. The sessions
// are memory and cannot roll back, so ending them for a write that then
// failed would sign a user out who was never deactivated. A crash between
// the commit and the call opens nothing: every use of a session rechecks
// the user.
func (s *Service) endSessions(ctx context.Context, name string) {
	if s.EndSessions == nil {
		return
	}
	end := s.EndSessions
	s.Store.AfterCommit(ctx, func() { end(name) })
}

// revokeTokens deletes the user's tokens (port.DeleteUserTokens, which the
// applier of another instance's changes shares).
func (s *Service) revokeTokens(ctx context.Context, name string) error {
	return port.DeleteUserTokens(ctx, s.Store.Tokens(), name) //nolint:wrapcheck // a store error
}

// revokeEncryptedPasswords deletes the named users' encrypted passwords
// (model.TokenPurposeEncryptedPassword tokens); the next request for one
// issues a new value. Each user holds at most one, so the list is one entry
// per user who ever asked, not every token. names are stored, so folded,
// names.
func (s *Service) revokeEncryptedPasswords(ctx context.Context, names ...string) error {
	var page kernel.Page
	for {
		tokens, next, err := s.Store.Tokens().List(
			ctx, port.TokenFilter{Purpose: model.TokenPurposeEncryptedPassword}, page,
		)
		if err != nil {
			return err //nolint:wrapcheck // a store error
		}
		for _, t := range tokens {
			sub, err := model.ParseSubject(t.Subject)
			if err != nil || sub.Kind != "users" ||
				!slices.Contains(names, model.FoldUsername(sub.Name)) {
				continue
			}
			if err := s.Store.Tokens().Delete(ctx, t.ID); err != nil &&
				!errors.Is(err, kernel.ErrNotFound) {
				return err //nolint:wrapcheck // a store error
			}
		}
		if next == "" {
			return nil
		}
		page.After = next
	}
}

// User returns one user, found by name in any case and named as stored.
func (s *Service) User(ctx context.Context, name string) (model.User, error) {
	//nolint:wrapcheck // ErrNotFound is the handler's 404
	return s.Store.Users().Get(ctx, model.FoldUsername(name))
}

// Users returns every user, ordered by name.
func (s *Service) Users(ctx context.Context) ([]model.User, error) {
	return all(ctx, s.Store.Users().List)
}

// UserPages walks the users a store page at a time, in Users' order, for a
// list written as it is read.
func (s *Service) UserPages() *kernel.Pages[model.User] {
	return kernel.NewPages(s.Store.Users().List, 0)
}

// --- Groups ----------------------------------------------------------------

// GroupPatch holds the fields an update changes; nil leaves a field as it is.
type GroupPatch struct {
	Description     *string
	AutoJoin        *bool
	AdminPrivileges *bool
	Members         *[]string
	WatchManager    *bool
	PolicyManager   *bool
	ReportsManager  *bool
	// The fields only Access v2 sets; the legacy API leaves them nil.
	ExternalID       *string
	PolicyViewer     *bool
	ResourcesManager *bool
	ManageWebhook    *bool
}

// PutGroup creates g, or replaces every field of an existing group, and
// reports whether it created it. members, when not nil, replaces the
// membership; otherwise an existing group keeps its members. Member names
// are folded; the group's name keeps its case.
func (s *Service) PutGroup(ctx context.Context, g model.Group, members *[]string) (bool, error) {
	if err := validName("group", g.Name); err != nil {
		return false, err
	}
	var created bool
	err := s.tx(ctx, func(ctx context.Context) error {
		old, err := s.Store.Groups().Get(ctx, g.Name)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			created = true
		case err != nil:
			return err //nolint:wrapcheck // a store error
		}
		next := g
		next.Realm, next.Members = model.RealmInternal, nil
		switch {
		case members != nil:
			if err := s.requireUsers(ctx, *members); err != nil {
				return err
			}
			next.Members = sortedUnique(model.FoldUsernames(*members))
		case !created:
			next.Members = old.Members
		}
		if !created {
			next.ExternalID = old.ExternalID
			next.Roles.ResourcesManager, next.Roles.ManageWebhook = old.Roles.ResourcesManager, old.Roles.ManageWebhook
			next.Roles.PlatformAuditor, next.Roles.PolicyViewer = old.Roles.PlatformAuditor, old.Roles.PolicyViewer
			return s.Store.Groups().Update(ctx, next) //nolint:wrapcheck // a store error
		}
		return s.Store.Groups().Create(ctx, next) //nolint:wrapcheck // a store error
	})
	return created, err
}

// PatchGroup changes the fields p carries; Members, when present, replaces
// the membership.
func (s *Service) PatchGroup(ctx context.Context, name string, p GroupPatch) error {
	return s.tx(ctx, func(ctx context.Context) error {
		g, err := s.Store.Groups().Get(ctx, name)
		if err != nil {
			return err //nolint:wrapcheck // ErrNotFound is the handler's 404
		}
		set(&g.Description, p.Description)
		set(&g.AutoJoin, p.AutoJoin)
		set(&g.AdminPrivileges, p.AdminPrivileges)
		set(&g.Roles.WatchManager, p.WatchManager)
		set(&g.Roles.PolicyManager, p.PolicyManager)
		set(&g.Roles.ReportsManager, p.ReportsManager)
		set(&g.ExternalID, p.ExternalID)
		set(&g.Roles.PolicyViewer, p.PolicyViewer)
		set(&g.Roles.ResourcesManager, p.ResourcesManager)
		set(&g.Roles.ManageWebhook, p.ManageWebhook)
		if p.Members != nil {
			if err := s.requireUsers(ctx, *p.Members); err != nil {
				return err
			}
			g.Members = sortedUnique(model.FoldUsernames(*p.Members))
		}
		return s.Store.Groups().Update(ctx, g) //nolint:wrapcheck // a store error
	})
}

// DeleteGroup removes a group, its group/project memberships and, in the same
// transaction, its grants in every permission: a grant left behind would
// pass to a later group of the same name. The seeded readers group is no
// exception (no JFrog source protects it, and jf rt group-delete makes
// none); seeding runs once, so it does not come back.
func (s *Service) DeleteGroup(ctx context.Context, name string) error {
	return s.tx(ctx, func(ctx context.Context) error {
		if err := (project.Service{Store: s.Store}).RemovePrincipalMemberships(ctx, model.PrincipalGroup, name); err != nil {
			return fmt.Errorf("project assignments: %w", err)
		}
		if err := s.Store.Groups().Delete(ctx, name); err != nil {
			return err //nolint:wrapcheck // ErrNotFound is the handler's 404
		}
		perms, err := all(ctx, s.Store.Permissions().List)
		if err != nil {
			return err
		}
		for _, p := range perms {
			if !dropGroupGrants(p, name) {
				continue
			}
			if err := s.Store.Permissions().Update(ctx, p); err != nil {
				return err //nolint:wrapcheck // a store error
			}
		}
		return nil
	})
}

// dropGroupGrants removes group's grants from p and reports whether it had
// any.
func dropGroupGrants(p model.Permission, group string) bool {
	dropped := false
	for _, r := range p.Resources {
		if _, ok := r.Actions.Groups[group]; ok {
			delete(r.Actions.Groups, group)
			dropped = true
		}
	}
	return dropped
}

// Group returns one group with its members.
func (s *Service) Group(ctx context.Context, name string) (model.Group, error) {
	return s.Store.Groups().Get(ctx, name) //nolint:wrapcheck // ErrNotFound is the handler's 404
}

// Groups returns every group, ordered by name.
func (s *Service) Groups(ctx context.Context) ([]model.Group, error) {
	return all(ctx, s.Store.Groups().List)
}

// GroupPages walks the groups a store page at a time, in Groups' order, for
// a list written as it is read.
func (s *Service) GroupPages() *kernel.Pages[model.Group] {
	return kernel.NewPages(s.Store.Groups().List, 0)
}

// --- Locks and expiry --------------------------------------------------------

// ExpirePasswords forces each named user to set a new password before the
// next login, revokes their encrypted passwords, and returns the names that
// matched no user, as the request spelled them.
func (s *Service) ExpirePasswords(ctx context.Context, names []string) ([]string, error) {
	var unknown []string
	err := s.tx(ctx, func(ctx context.Context) error {
		unknown = nil
		var expired []string
		for _, n := range sortedUnique(names) {
			u, err := s.Store.Users().Get(ctx, model.FoldUsername(n))
			if errors.Is(err, kernel.ErrNotFound) {
				unknown = append(unknown, n)
				continue
			}
			if err != nil {
				return err //nolint:wrapcheck // a store error
			}
			u.PasswordExpired = true
			if err := s.Store.Users().Update(ctx, u); err != nil {
				return err //nolint:wrapcheck // a store error
			}
			expired = append(expired, u.Name)
		}
		if len(expired) == 0 {
			return nil
		}
		return s.revokeEncryptedPasswords(ctx, expired...)
	})
	return unknown, err
}

// UnexpirePassword clears an administrator's forced password change and
// restarts the password's age, so the policy does not expire it again at
// once.
func (s *Service) UnexpirePassword(ctx context.Context, name string) error {
	return s.tx(ctx, func(ctx context.Context) error {
		u, err := s.Store.Users().Get(ctx, model.FoldUsername(name))
		if err != nil {
			return err //nolint:wrapcheck // ErrNotFound is the handler's 404
		}
		u.PasswordExpired, u.PasswordChanged = false, s.now()
		return s.Store.Users().Update(ctx, u) //nolint:wrapcheck // a store error
	})
}

// ChangePassword replaces name's password with newPassword once oldPassword
// verifies, which the legacy password change asks of every caller,
// administrators included. An expired old password still verifies:
// changing it is how an expired password is replaced. confirm must repeat
// newPassword, and the password policy applies as for any password set.
//
// A wrong old password counts against the user lock policy as a wrong login
// does. The request is already authenticated, possibly by a token, so
// without the count this would be a way to guess the password without
// limit.
func (s *Service) ChangePassword(
	ctx context.Context,
	name, oldPassword, newPassword, confirm string,
) error {
	name = model.FoldUsername(name)
	u, err := s.Store.Users().Get(ctx, name)
	if err != nil {
		return err //nolint:wrapcheck // ErrNotFound is the handler's 404
	}
	if u.Status == model.UserLocked {
		return invalidf("user %q is locked", name)
	}
	if !passwordMatches(u, oldPassword) {
		s.recordFailure(ctx, name)
		return invalidf("the old password is incorrect")
	}
	switch {
	case newPassword != confirm:
		return invalidf("the new passwords do not match")
	case newPassword == "":
		return invalidf("the new password is required")
	}
	return s.tx(ctx, func(ctx context.Context) error {
		cur, err := s.Store.Users().Get(ctx, name)
		if err != nil {
			return err //nolint:wrapcheck // ErrNotFound is the handler's 404
		}
		// The old password was checked outside the transaction, so the
		// Argon2 work holds no lock; a change that landed since makes it
		// stale.
		if !bytes.Equal(cur.PasswordHash, u.PasswordHash) {
			return invalidf("the old password is incorrect")
		}
		if err := s.setPassword(ctx, &cur, newPassword, s.now(), false); err != nil {
			return err
		}
		return s.Store.Users().Update(ctx, cur) //nolint:wrapcheck // a store error
	})
}

// passwordMatches reports whether password is u's internal password, for a
// user who may sign in with one at all. CheckPassword's only error is a
// stored hash it cannot read, which matches nothing.
func passwordMatches(u model.User, password string) bool {
	if len(u.PasswordHash) == 0 || u.InternalPasswordDisabled ||
		(u.Status != "" && u.Status != model.UserEnabled) {
		return false
	}
	same, err := authn.CheckPassword(u.PasswordHash, password)
	return err == nil && same
}

// recordFailure counts a wrong password against the lock policy. Best
// effort, as the authenticator's count is: failing to count must not turn
// the refusal into a 500.
func (s *Service) recordFailure(ctx context.Context, name string) {
	p, err := s.LockPolicy(ctx)
	if err != nil || !p.Enabled {
		return
	}
	_ = (login.Failures{Store: s.Store, Now: s.Now}).RecordFailedLogin(ctx, name, p.LoginAttempts)
}

// Locked returns the names of locked users.
func (s *Service) Locked(ctx context.Context) ([]string, error) {
	return s.Store.Users().Locked(ctx) //nolint:wrapcheck // a store error
}

// LockedPages walks the locked users' names a store page at a time, in
// Locked's order, for a list written as it is read.
func (s *Service) LockedPages() *kernel.Pages[string] {
	return kernel.NewPages(s.Store.Users().LockedPage, 0)
}

// Unlock unlocks the named users, in whatever case they are spelled;
// unknown names are ignored. RTFACT-29660 reports that 7.55.13's
// unlockUsers ignores TEST_user for the user test_user, a bug against
// Access's own rule, so this does not follow it. An empty list is refused,
// so a client bug cannot read as "unlock nobody".
func (s *Service) Unlock(ctx context.Context, names []string) error {
	if len(names) == 0 {
		return invalidf("name at least one user to unlock")
	}
	//nolint:wrapcheck // a store error
	return s.Store.Users().Unlock(ctx, model.FoldUsernames(names)...)
}

// UnlockAll unlocks every locked user.
func (s *Service) UnlockAll(ctx context.Context) error {
	return s.Store.Users().Unlock(ctx) //nolint:wrapcheck // a store error
}

// LockPolicy returns the user lock policy.
func (s *Service) LockPolicy(ctx context.Context) (model.UserLockPolicy, error) {
	return authn.LockPolicy(ctx, s.Store.Settings()) //nolint:wrapcheck // already wrapped
}

// CheckLockPolicy returns p as SetLockPolicy stores it: no loginAttempts
// means the default. Every surface that writes the policy, the REST APIs
// and the descriptor, checks it here, so they accept and store alike.
func CheckLockPolicy(p model.UserLockPolicy) (model.UserLockPolicy, error) {
	if p.LoginAttempts == 0 {
		p.LoginAttempts = authn.DefaultLoginAttempts
	}
	if p.LoginAttempts < 1 {
		return p, invalidf("loginAttempts must be at least 1")
	}
	return p, nil
}

// CheckExpirationPolicy refuses what SetExpirationPolicy refuses.
func CheckExpirationPolicy(p model.PasswordExpirationPolicy) error {
	if p.MaxAgeDays < 1 {
		return invalidf("passwordMaxAge must be at least 1 day")
	}
	return nil
}

// CheckPasswordEncryption refuses a policy other than the three 7.x has.
func CheckPasswordEncryption(p accessapi.PasswordEncryption) error {
	switch p {
	case accessapi.EncryptionSupported, accessapi.EncryptionRequired, accessapi.EncryptionUnsupported:
		return nil
	}
	return invalidf("encryptionPolicy must be REQUIRED, SUPPORTED or UNSUPPORTED")
}

// SetLockPolicy stores p. Disabling the policy also clears every lock, as
// Artifactory does, so turning it off is never a way to strand users.
func (s *Service) SetLockPolicy(ctx context.Context, p model.UserLockPolicy) error {
	p, err := CheckLockPolicy(p)
	if err != nil {
		return err
	}
	return s.tx(ctx, func(ctx context.Context) error {
		if err := s.Store.Settings().
			Put(ctx, settings.SettingUserLockPolicy, p); err != nil {
			return err //nolint:wrapcheck // a store error
		}
		if !p.Enabled {
			return s.Store.Users().Unlock(ctx) //nolint:wrapcheck // a store error
		}
		return nil
	})
}

// ExpirationPolicy returns the password expiration policy.
func (s *Service) ExpirationPolicy(ctx context.Context) (model.PasswordExpirationPolicy, error) {
	return authn.ExpirationPolicy(ctx, s.Store.Settings()) //nolint:wrapcheck // already wrapped
}

// SetExpirationPolicy stores p and returns what was stored.
func (s *Service) SetExpirationPolicy(
	ctx context.Context,
	p model.PasswordExpirationPolicy,
) (model.PasswordExpirationPolicy, error) {
	if err := CheckExpirationPolicy(p); err != nil {
		return p, err
	}
	if err := s.tx(ctx, func(ctx context.Context) error {
		return s.Store.Settings().Put(ctx, settings.SettingPasswordExpirationPolicy, p)
	}); err != nil {
		return p, err //nolint:wrapcheck // a store error
	}
	return p, nil
}

// AccessLockPolicy is the Access user lock policy: one document over the
// lock policy, the password expiration policy and the AccessLockSettings, so
// the Access and Artifactory APIs read and write the same state.
type AccessLockPolicy struct {
	// Attempts is the lock limit while locking is on, and 0 while it is off.
	Attempts int
	// PasswordExpiryDays is the maximum password age while expiry is on,
	// and 0 while it is off.
	PasswordExpiryDays int
	model.AccessLockSettings
}

// AccessLockPolicy returns the Access view of the policies, mapped as JFrog
// documents: enabled with loginAttempts is attempts, disabled is 0.
func (s *Service) AccessLockPolicy(ctx context.Context) (AccessLockPolicy, error) {
	store := s.Store.Settings()
	lock, err := authn.LockPolicy(ctx, store)
	if err != nil {
		return AccessLockPolicy{}, err //nolint:wrapcheck // already wrapped
	}
	expiry, err := authn.ExpirationPolicy(ctx, store)
	if err != nil {
		return AccessLockPolicy{}, err //nolint:wrapcheck // already wrapped
	}
	access, err := authn.AccessLockSettings(ctx, store)
	if err != nil {
		return AccessLockPolicy{}, err //nolint:wrapcheck // already wrapped
	}
	p := AccessLockPolicy{AccessLockSettings: access}
	if lock.Enabled {
		p.Attempts = lock.LoginAttempts
	}
	if expiry.Enabled {
		p.PasswordExpiryDays = expiry.MaxAgeDays
	}
	return p, nil
}

// SetAccessLockPolicy stores p and returns it. A 0 turns locking or expiry
// off but keeps the stored limit or age, which the Artifactory API goes on
// reporting beside enabled false. Turning locking off clears every lock, as
// SetLockPolicy does.
func (s *Service) SetAccessLockPolicy(
	ctx context.Context,
	p AccessLockPolicy,
) (AccessLockPolicy, error) {
	switch {
	case p.Attempts < 0 || p.Attempts > 100:
		return p, invalidf("attempts must be from 0 through 100")
	case p.SecondsToUnlock < 0:
		return p, invalidf("secondsToUnlock must not be negative")
	case p.PasswordExpiryDays < 0:
		return p, invalidf("passwordExpiryDays must not be negative")
	}
	return p, s.tx(ctx, func(ctx context.Context) error {
		store := s.Store.Settings()
		lock, err := authn.LockPolicy(ctx, store)
		if err != nil {
			return err //nolint:wrapcheck // already wrapped
		}
		expiry, err := authn.ExpirationPolicy(ctx, store)
		if err != nil {
			return err //nolint:wrapcheck // already wrapped
		}
		if lock.Enabled = p.Attempts > 0; lock.Enabled {
			lock.LoginAttempts = p.Attempts
		}
		if expiry.Enabled = p.PasswordExpiryDays > 0; expiry.Enabled {
			expiry.MaxAgeDays = p.PasswordExpiryDays
		}
		for _, w := range []struct {
			key string
			v   any
		}{
			{settings.SettingUserLockPolicy, lock},
			{settings.SettingPasswordExpirationPolicy, expiry},
			{settings.SettingAccessLockSettings, p.AccessLockSettings},
		} {
			if err := store.Put(ctx, w.key, w.v); err != nil {
				return err //nolint:wrapcheck // a store error
			}
		}
		if !lock.Enabled {
			return s.Store.Users().Unlock(ctx) //nolint:wrapcheck // a store error
		}
		return nil
	})
}

// --- Helpers -----------------------------------------------------------------

func set[T any](dst *T, v *T) {
	if v != nil {
		*dst = *v
	}
}

func sortedUnique(names []string) []string {
	out := slices.Clone(names)
	slices.Sort(out)
	return slices.Compact(out)
}

// requireGroups refuses the first of groups, in name order, that is no
// group, with the 400 the user routes answer for it. The stores word their
// own "not found" differently (#1433), so the service checks inside the
// write's transaction rather than passing a store's text to the client. The
// words are those the permission routes use for an unknown group; JFrog
// documents only the 400 ("Bad Request - Invalid input").
func (s *Service) requireGroups(ctx context.Context, groups []string) error {
	for _, g := range sortedUnique(groups) {
		_, err := s.Store.Groups().Get(ctx, g)
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			return invalidf("Group '%s' does not exist", g)
		case err != nil:
			return err //nolint:wrapcheck // a store error
		}
	}
	return nil
}

// requireUsers is requireGroups for a legacy group's members. It finds a
// member by its folded name and names one it does not find as the request
// spells it, as the permission routes name an unknown user.
func (s *Service) requireUsers(ctx context.Context, users []string) error {
	for _, u := range sortedUnique(users) {
		_, err := s.Store.Users().Get(ctx, model.FoldUsername(u))
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			return invalidf("User '%s' does not exist", u)
		case err != nil:
			return err //nolint:wrapcheck // a store error
		}
	}
	return nil
}

// all collects every page of a list.
func all[T any](
	ctx context.Context,
	list func(context.Context, kernel.Page) ([]T, string, error),
) ([]T, error) {
	var (
		out  []T
		page kernel.Page
	)
	for {
		items, next, err := list(ctx, page)
		if err != nil {
			return nil, err
		}
		out = append(out, items...)
		if next == "" {
			return out, nil
		}
		page.After = next
	}
}
