package identitysync

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// State reads the entity ref names as the store holds it and returns the
// change that carries it there: an upsert with its state, or a delete when
// it no longer exists. federable is false for an entity that never travels,
// a purposed token.
func State(ctx context.Context, st port.Store, ref port.IdentityRef) (c api.IdentityChange, federable bool, err error) {
	c = api.IdentityChange{Entity: ref.Entity, Key: ref.Key, Operation: api.IdentityUpsert}
	switch ref.Entity {
	case api.IdentityUsers:
		if api.BuiltinUser(ref.Key) {
			return c, false, nil
		}
		var u model.User
		if u, err = st.Users().Get(ctx, ref.Key); err == nil {
			c.Payload.User = new(userOf(u))
		}
	case api.IdentityGroups:
		var g model.Group
		if g, err = st.Groups().Get(ctx, ref.Key); err == nil {
			c.Payload.Group = new(groupOf(g))
		}
	case api.IdentityPermissions:
		var p model.Permission
		if p, err = st.Permissions().Get(ctx, ref.Key); err == nil {
			c.Payload.Permission = new(permissionOf(p))
		}
	case api.IdentityTokens:
		var t model.Token
		if t, err = st.Tokens().Get(ctx, ref.Key); err == nil {
			if t.Purpose != "" {
				return c, false, nil
			}
			c.Payload.Token = new(tokenOf(t))
		}
	case api.IdentityProjects:
		c.Payload.Project, err = projectState(ctx, st.Projects(), ref.Key)
	case api.IdentityEnvironments:
		err = environmentsState(ctx, st.Projects(), ref.Key, &c.Payload)
	default:
		return c, false, fmt.Errorf("identity entity %q: %w", ref.Entity, kernel.ErrInvalid)
	}
	if errors.Is(err, kernel.ErrNotFound) {
		return api.IdentityChange{Entity: ref.Entity, Key: ref.Key, Operation: api.IdentityDelete}, true, nil
	}
	if err != nil {
		return c, false, fmt.Errorf("read %s %q: %w", ref.Entity, ref.Key, err)
	}
	return c, true, nil
}

func projectState(ctx context.Context, projects port.ProjectStore, key string) (*api.FederatedProject, error) {
	p, err := projects.Get(ctx, key)
	if err != nil {
		return nil, err //nolint:wrapcheck // State names the entity
	}
	roles, err := projects.Roles(ctx, key)
	if err != nil {
		return nil, err //nolint:wrapcheck // State names the entity
	}
	envs, err := projects.Environments(ctx, key)
	if err != nil {
		return nil, err //nolint:wrapcheck // State names the entity
	}
	out := projectOf(p)
	for _, r := range roles {
		out.Roles = append(out.Roles, roleOf(r))
	}
	for _, e := range envs {
		out.Environments = append(out.Environments, e.Name)
	}
	for _, typ := range []model.PrincipalType{model.PrincipalGroup, model.PrincipalUser} {
		members, err := projects.Members(ctx, key, typ)
		if err != nil {
			return nil, err //nolint:wrapcheck // State names the entity
		}
		for _, m := range members {
			out.Members = append(out.Members, api.FederatedMember{
				Type: string(m.Type), Name: m.Name, Roles: slices.Clone(m.Roles),
			})
		}
	}
	return &out, nil
}

func environmentsState(ctx context.Context, projects port.ProjectStore, key string, into *api.IdentityPayload) error {
	role, name, ok := api.ParseEnvironmentsKey(key)
	switch {
	case !ok:
		return fmt.Errorf("environments key %q: %w", key, kernel.ErrInvalid)
	case role:
		r, err := projects.Role(ctx, "", name)
		if err != nil {
			return err //nolint:wrapcheck // State names the entity
		}
		into.Role = new(roleOf(r))
		return nil
	}
	envs, err := projects.Environments(ctx, "")
	if err != nil {
		return err //nolint:wrapcheck // State names the entity
	}
	if !slices.ContainsFunc(envs, func(e model.Environment) bool { return e.Name == name }) {
		return fmt.Errorf("global environment %q: %w", name, kernel.ErrNotFound)
	}
	into.Environment = &api.FederatedEnvironment{Name: name}
	return nil
}

// utc keeps a payload's times comparable across instances and engines; a
// zero time stays zero.
func utc(t time.Time) time.Time {
	if t.IsZero() {
		return time.Time{}
	}
	return t.UTC()
}

func flagsOf(r model.RoleFlags) api.FederatedRoleFlags { return api.FederatedRoleFlags(r) }

func flagsFrom(r api.FederatedRoleFlags) model.RoleFlags { return model.RoleFlags(r) }

// userOf leaves MFA out: the status is instance-local (research 44, XR-24),
// so it never travels, and the receiver keeps its own (userFrom).
func userOf(u model.User) api.FederatedUser {
	return api.FederatedUser{
		Name: u.Name, Email: u.Email, PasswordHash: string(u.PasswordHash), Admin: u.Admin,
		ProfileUpdatable: u.ProfileUpdatable, InternalPasswordDisabled: u.InternalPasswordDisabled,
		DisableUIAccess: u.DisableUIAccess, Realm: u.Realm, Status: string(u.Status),
		Groups: slices.Sorted(slices.Values(u.Groups)), Roles: flagsOf(u.Roles), Created: utc(u.Created),
		PasswordChanged: utc(u.PasswordChanged), PasswordExpired: u.PasswordExpired,
		SignInPending: u.SignInPending, ExternalID: u.ExternalID,
	}
}

// userFrom is u as a stored user; the receiving instance's login bookkeeping
// and MFA status are kept from have. MFA is instance-local (research 44,
// XR-24, decision 15): a peer's status never overwrites the receiver's, a
// user the receiver creates starts at NONE, and the enrolment (user_mfa)
// never travels.
//
// The sign-in mark (P22 owner decision 55) is taken from the source for a
// user the receiver creates. For a user it holds the mark only ever goes
// from set to cleared: a first sign-in here cleared it under this
// instance's own scim.sign_in_provider, and a change the source published
// before it learned of that sign-in must not lock the user out again.
func userFrom(u api.FederatedUser, have model.User) model.User {
	mfa, pending := have.MFA, have.SignInPending && u.SignInPending
	if have.Name == "" {
		mfa, pending = model.MFANone, u.SignInPending
	}
	out := model.User{
		Name: u.Name, Email: u.Email, Admin: u.Admin, ProfileUpdatable: u.ProfileUpdatable,
		InternalPasswordDisabled: u.InternalPasswordDisabled, DisableUIAccess: u.DisableUIAccess,
		Realm: u.Realm, Status: model.UserStatus(u.Status), MFA: mfa,
		Groups: slices.Clone(u.Groups), Roles: flagsFrom(u.Roles), Created: u.Created,
		PasswordChanged: u.PasswordChanged, PasswordExpired: u.PasswordExpired,
		LastLoggedIn: have.LastLoggedIn, FailedLogins: have.FailedLogins,
		SignInPending: pending, ExternalID: u.ExternalID,
	}
	if u.PasswordHash != "" {
		out.PasswordHash = []byte(u.PasswordHash)
	}
	return out
}

func groupOf(g model.Group) api.FederatedGroup {
	return api.FederatedGroup{
		Name: g.Name, Description: g.Description, AutoJoin: g.AutoJoin,
		AdminPrivileges: g.AdminPrivileges, Realm: g.Realm, RealmAttributes: g.RealmAttributes,
		ExternalID: g.ExternalID, Roles: flagsOf(g.Roles),
	}
}

// groupFrom is g as a stored group with members, which the receiving
// instance keeps: they travel with each user.
func groupFrom(g api.FederatedGroup, members []string) model.Group {
	return model.Group{
		Name: g.Name, Description: g.Description, AutoJoin: g.AutoJoin,
		AdminPrivileges: g.AdminPrivileges, Realm: g.Realm, RealmAttributes: g.RealmAttributes,
		ExternalID: g.ExternalID, Roles: flagsFrom(g.Roles), Members: members,
	}
}

func permissionOf(p model.Permission) api.FederatedPermission {
	out := api.FederatedPermission{
		Name: p.Name, Description: p.Description, Created: utc(p.Created), Updated: utc(p.Updated),
		Resources: make(map[api.ResourceType]api.FederatedResource, len(p.Resources)),
	}
	for rt, r := range p.Resources {
		res := api.FederatedResource{
			Actions: api.FederatedGrants{Users: maps.Clone(r.Actions.Users), Groups: maps.Clone(r.Actions.Groups)},
			Targets: make(map[string]api.FederatedTarget, len(r.Targets)),
		}
		for name, t := range r.Targets {
			res.Targets[name] = api.FederatedTarget{Include: slices.Clone(t.Include), Exclude: slices.Clone(t.Exclude)}
		}
		out.Resources[rt] = res
	}
	return out
}

func permissionFrom(p api.FederatedPermission) model.Permission {
	out := model.Permission{
		Name: p.Name, Description: p.Description, Created: p.Created, Updated: p.Updated,
		Resources: make(map[api.ResourceType]model.Resource, len(p.Resources)),
	}
	for rt, r := range p.Resources {
		res := model.Resource{
			Actions: model.Grants{Users: maps.Clone(r.Actions.Users), Groups: maps.Clone(r.Actions.Groups)},
			Targets: make(map[string]model.Target, len(r.Targets)),
		}
		for name, t := range r.Targets {
			res.Targets[name] = model.Target{Include: slices.Clone(t.Include), Exclude: slices.Clone(t.Exclude)}
		}
		out.Resources[rt] = res
	}
	return out
}

func tokenOf(t model.Token) api.FederatedToken {
	return api.FederatedToken{
		ID: t.ID, Subject: t.Subject, Scope: t.Scope.String(), Audience: t.Audience,
		Description: t.Description, ProjectKey: t.ProjectKey, IssuedAt: utc(t.IssuedAt),
		ExpiresAt: utc(t.ExpiresAt), Refreshable: t.Refreshable, Revocable: t.Revocable,
		AccessDigest: slices.Clone(t.AccessDigest), RefreshDigest: slices.Clone(t.RefreshDigest),
		ReferenceDigest: slices.Clone(t.ReferenceDigest), Identity: string(t.Identity),
	}
}

func tokenFrom(t api.FederatedToken) (model.Token, error) {
	out := model.Token{
		ID: t.ID, Subject: t.Subject, Audience: t.Audience, Description: t.Description,
		ProjectKey: t.ProjectKey, IssuedAt: t.IssuedAt, ExpiresAt: t.ExpiresAt,
		Refreshable: t.Refreshable, Revocable: t.Revocable,
		AccessDigest: slices.Clone(t.AccessDigest), RefreshDigest: slices.Clone(t.RefreshDigest),
		ReferenceDigest: slices.Clone(t.ReferenceDigest), Identity: kernel.TokenIdentity(t.Identity),
	}
	if t.Scope != "" {
		scope, err := kernel.ParseScope(t.Scope)
		if err != nil {
			return out, fmt.Errorf("token %q scope: %w: %w", t.ID, kernel.ErrInvalid, err)
		}
		out.Scope = scope
	}
	return out, nil
}

func projectOf(p model.Project) api.FederatedProject {
	return api.FederatedProject{
		Key: p.Key, DisplayName: p.DisplayName, Description: p.Description,
		AdminPrivileges: api.FederatedProjectPrivileges(p.AdminPrivileges),
	}
}

func roleOf(r model.Role) api.FederatedRole {
	return api.FederatedRole{
		Name: r.Name, Type: string(r.Type), Description: r.Description,
		Environments: slices.Clone(r.Environments), Actions: slices.Clone(r.Actions),
	}
}

func roleFrom(projectKey string, r api.FederatedRole) model.Role {
	return model.Role{
		ProjectKey: projectKey, Name: r.Name, Type: model.RoleType(r.Type), Description: r.Description,
		Environments: slices.Clone(r.Environments), Actions: slices.Clone(r.Actions),
	}
}

// order ranks a change for publication: deletes first, dependants before
// what they name, then upserts in api.IdentityEntities order, so a target
// that applies them in turn never finds a reference missing.
func order(c api.IdentityChange) int {
	rank := slices.Index(api.IdentityEntities(), c.Entity)
	if c.Operation == api.IdentityDelete {
		return -1 - rank
	}
	return rank
}

// sortForPublication orders changes by order, then by key: ascending for
// upserts and descending for deletes, so a global environment comes before
// the global roles that name it ("environment:" sorts before "role:") and
// after them when both go. A fixed order also keeps what two stores publish
// for the same write the same.
func sortForPublication(changes []api.IdentityChange) {
	slices.SortFunc(changes, func(a, b api.IdentityChange) int {
		if c := cmp.Compare(order(a), order(b)); c != 0 {
			return c
		}
		if a.Operation == api.IdentityDelete {
			return cmp.Compare(b.Key, a.Key)
		}
		return cmp.Compare(a.Key, b.Key)
	})
}
