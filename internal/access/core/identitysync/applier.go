package identitysync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	"github.com/weaveplatform/artifactweave/internal/access/core/project"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

var _ api.IdentityApplier = Applier{}

// Applier applies identity changes from another instance with it as the
// authority (api.IdentityApplier). Every write runs with
// port.QuietIdentityChanges, so nothing it applies is published again, and
// with port.WithAppliedFrom, so the lifecycle event this instance stages
// for it names the source.
type Applier struct {
	Store port.Store
	// Repositories changes the repositories a deleted project owns, in the
	// delete's transaction. Nil is an access-only embedding, which has no
	// repositories: the project's own records are deleted alone.
	Repositories artifactsapi.Repositories
}

// Apply applies a.Change (api.IdentityApplier.Apply).
func (ap Applier) Apply(ctx context.Context, a api.IdentityApply) error {
	if err := validate(a); err != nil {
		return err
	}
	if a.Change.Entity == api.IdentityUsers && api.BuiltinUser(a.Change.Key) {
		// Each instance's own, whatever the source sent and override or not:
		// replacing the administrator would lock its operators out.
		return nil
	}
	// Quiet toward the identity feed, so nothing applied is published back;
	// named toward the lifecycle collector, which an applied write still
	// reports to (port.LifecycleChanges). The origin is the sender's, not
	// the stored owner apply reads: an override applies another peer's
	// change to an entity the first one owned.
	ctx = port.WithAppliedFrom(port.QuietIdentityChanges(ctx), a.Origin)
	// The refusals are answers the caller acts on, so they are found by a
	// pass that writes nothing, before the transaction: returned from inside
	// it they would fail a caller's SQL transaction this call joined. The
	// writing pass checks again, in the transaction.
	if err := ap.apply(ctx, a, true); err != nil {
		return err
	}
	//nolint:wrapcheck // apply names its failures
	return ap.Store.Tx(ctx, func(ctx context.Context) error { return ap.apply(ctx, a, false) })
}

// apply decides what a does here and, unless dry, does it.
func (ap Applier) apply(ctx context.Context, a api.IdentityApply, dry bool) error {
	ref := port.IdentityRef{Entity: a.Change.Entity, Key: a.Change.Key}
	origin, err := ap.origin(ctx, ref)
	if err != nil {
		return err
	}
	have, _, err := State(ctx, ap.Store, ref)
	if err != nil {
		return err
	}
	exists, owned := have.Operation == api.IdentityUpsert, origin == a.Origin
	switch {
	case a.Change.Operation == api.IdentityDelete && exists && !owned && !a.Override:
		// The entity is this instance's own, or another origin's.
		return nil
	case dry && a.Change.Operation == api.IdentityDelete:
		return nil
	case a.Change.Operation == api.IdentityDelete:
		if exists {
			if err := ap.remove(ctx, ref); err != nil {
				return err
			}
		}
		return ap.forget(ctx, ref)
	case exists && samePayload(have.Payload, a.Change.Payload):
		if dry || !owned && !a.Override {
			return nil
		}
		if err := ap.ownToken(ctx, ref, a.Origin); err != nil {
			return err
		}
		return ap.mark(ctx, ref, a.Origin)
	case exists && !owned && !a.Override && samePayload(untimed(have.Payload), untimed(a.Change.Payload)):
		// Every instance seeds Anything and Any Remote (authn.seed) with equal
		// grants but its own times, so a permission equal but for its times is
		// no conflict: without this each target held both seeds as conflicts
		// that never cleared (#2048). It stays the target's own, as an equal
		// entity does above; an administrator's change on either side still
		// conflicts. Only here: an owned permission or an override still writes
		// the source's times, so the target answers them.
		return nil
	case exists && !owned && !a.Override:
		return fmt.Errorf("%s %q from %s: %w: %w", ref.Entity, ref.Key, a.Origin,
			api.ErrIdentityConflict, kernel.ErrConflict)
	}
	if err := ap.write(ctx, a.Origin, a.Change, exists, dry); err != nil || dry {
		return err
	}
	return ap.mark(ctx, ref, a.Origin)
}

// validate refuses a change Apply cannot place.
func validate(a api.IdentityApply) error {
	c := a.Change
	switch {
	case a.Origin == "":
		return fmt.Errorf("identity change without an origin: %w", kernel.ErrInvalid)
	case !c.Entity.Valid():
		return fmt.Errorf("identity entity %q: %w", c.Entity, kernel.ErrInvalid)
	case c.Key == "":
		return fmt.Errorf("%s change without a key: %w", c.Entity, kernel.ErrInvalid)
	case c.Operation == api.IdentityDelete:
		if c.Entity == api.IdentityEnvironments {
			if _, _, ok := api.ParseEnvironmentsKey(c.Key); !ok {
				return fmt.Errorf("environments key %q: %w", c.Key, kernel.ErrInvalid)
			}
		}
		return nil
	case c.Operation != api.IdentityUpsert:
		return fmt.Errorf("identity operation %q: %w", c.Operation, kernel.ErrInvalid)
	}
	if key, ok := payloadKey(c); !ok || key != c.Key {
		return fmt.Errorf("%s %q: the payload is not that entity's: %w", c.Entity, c.Key, kernel.ErrInvalid)
	}
	return nil
}

// payloadKey is the key of the entity the payload holds, and whether the
// payload holds exactly the entity type's field.
func payloadKey(c api.IdentityChange) (string, bool) {
	p := c.Payload
	set := 0
	for _, present := range []bool{
		p.User != nil, p.Group != nil, p.Permission != nil, p.Token != nil,
		p.Project != nil, p.Environment != nil, p.Role != nil,
	} {
		if present {
			set++
		}
	}
	if set != 1 {
		return "", false
	}
	switch {
	case c.Entity == api.IdentityUsers && p.User != nil:
		return p.User.Name, true
	case c.Entity == api.IdentityGroups && p.Group != nil:
		return p.Group.Name, true
	case c.Entity == api.IdentityPermissions && p.Permission != nil:
		return p.Permission.Name, true
	case c.Entity == api.IdentityTokens && p.Token != nil:
		return p.Token.ID, true
	case c.Entity == api.IdentityProjects && p.Project != nil:
		return p.Project.Key, true
	case c.Entity == api.IdentityEnvironments && p.Environment != nil:
		return api.EnvironmentKey(p.Environment.Name), true
	case c.Entity == api.IdentityEnvironments && p.Role != nil:
		return api.GlobalRoleKey(p.Role.Name), true
	}
	return "", false
}

// samePayload compares payloads by their wire form, which is what another
// instance would hold; times are UTC on both sides (State).
func samePayload(a, b api.IdentityPayload) bool {
	ja, errA := json.Marshal(normalised(a))
	jb, errB := json.Marshal(normalised(b))
	return errA == nil && errB == nil && string(ja) == string(jb)
}

// untimed is p without a permission's Created and Updated, which each
// instance sets for itself when it seeds the same permission.
func untimed(p api.IdentityPayload) api.IdentityPayload {
	if v := p.Permission; v != nil {
		c := *v
		c.Created, c.Updated = time.Time{}, time.Time{}
		p.Permission = &c
	}
	return p
}

// normalised is p with its times in UTC and its lists in the order State
// reads them, so an equal entity compares equal however it was sent.
func normalised(p api.IdentityPayload) api.IdentityPayload {
	if u := p.User; u != nil {
		c := *u
		c.Created, c.PasswordChanged = utc(c.Created), utc(c.PasswordChanged)
		c.Groups = slices.Sorted(slices.Values(c.Groups))
		p.User = &c
	}
	if v := p.Permission; v != nil {
		c := *v
		c.Created, c.Updated = utc(c.Created), utc(c.Updated)
		p.Permission = &c
	}
	if t := p.Token; t != nil {
		c := *t
		c.IssuedAt, c.ExpiresAt = utc(c.IssuedAt), utc(c.ExpiresAt)
		p.Token = &c
	}
	return p
}

func (ap Applier) origin(ctx context.Context, ref port.IdentityRef) (string, error) {
	origin, err := ap.Store.Origins().Get(ctx, ref)
	if errors.Is(err, kernel.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read origin of %s %q: %w", ref.Entity, ref.Key, err)
	}
	return origin, nil
}

func (ap Applier) mark(ctx context.Context, ref port.IdentityRef, origin string) error {
	if err := ap.Store.Origins().Put(ctx, ref, origin); err != nil {
		return fmt.Errorf("mark %s %q from %s: %w", ref.Entity, ref.Key, origin, err)
	}
	return nil
}

func (ap Applier) forget(ctx context.Context, ref port.IdentityRef) error {
	if err := ap.Store.Origins().Delete(ctx, ref); err != nil {
		return fmt.Errorf("forget origin of %s %q: %w", ref.Entity, ref.Key, err)
	}
	return nil
}

// remove deletes an entity that exists.
func (ap Applier) remove(ctx context.Context, ref port.IdentityRef) error {
	var err error
	switch ref.Entity {
	case api.IdentityUsers:
		// The tokens this instance issued for the user are its own records,
		// which no change from the source deletes: left behind, they would
		// act for the next user of the name (P22 owner decision 48).
		if err = port.DeleteUserTokens(ctx, ap.Store.Tokens(), ref.Key); err == nil {
			err = ap.Store.Users().Delete(ctx, ref.Key)
		}
	case api.IdentityGroups:
		err = ap.Store.Groups().Delete(ctx, ref.Key)
	case api.IdentityPermissions:
		err = ap.Store.Permissions().Delete(ctx, ref.Key)
	case api.IdentityTokens:
		err = ap.Store.Tokens().Delete(ctx, ref.Key)
	case api.IdentityProjects:
		if ap.Repositories == nil {
			err = ap.Store.Projects().Delete(ctx, ref.Key)
			break
		}
		// The repositories here stay and leave the project. One that kept the
		// key would belong to the next project that is given it, whose roles
		// would then reach it. An administrator's delete is refused while a
		// project holds repositories; the source's is not, since it has
		// already happened there and a refusal would stop the synchronisation.
		err = project.Service{Store: ap.Store, Repositories: ap.Repositories}.RemoveProject(ctx, ref.Key)
	case api.IdentityEnvironments:
		role, name, _ := api.ParseEnvironmentsKey(ref.Key)
		if role {
			err = ap.Store.Projects().DeleteRole(ctx, "", name)
		} else {
			err = ap.Store.Projects().DeleteEnvironment(ctx, "", name)
		}
	}
	if err != nil {
		return fmt.Errorf("delete %s %q: %w", ref.Entity, ref.Key, err)
	}
	return nil
}

// write creates or replaces the entity c holds, after checking that every
// entity it names is here; dry checks and writes nothing.
func (ap Applier) write(ctx context.Context, origin string, c api.IdentityChange, exists, dry bool) error {
	var err error
	switch c.Entity {
	case api.IdentityUsers:
		err = ap.writeUser(ctx, *c.Payload.User, exists, dry)
	case api.IdentityGroups:
		err = ap.writeGroup(ctx, *c.Payload.Group, exists, dry)
	case api.IdentityPermissions:
		err = ap.writePermission(ctx, *c.Payload.Permission, exists, dry)
	case api.IdentityTokens:
		err = ap.writeToken(ctx, origin, *c.Payload.Token, exists, dry)
	case api.IdentityProjects:
		err = ap.writeProject(ctx, *c.Payload.Project, exists, dry)
	case api.IdentityEnvironments:
		switch {
		case c.Payload.Role != nil:
			err = ap.writeGlobalRole(ctx, *c.Payload.Role, dry)
		case !exists && !dry:
			err = ap.Store.Projects().CreateEnvironment(ctx, model.Environment{Name: c.Payload.Environment.Name})
		}
	}
	if err != nil {
		return fmt.Errorf("apply %s %q: %w", c.Entity, c.Key, err)
	}
	return nil
}

// pending wraps a missing reference: the change waits for it.
func pending(what, name string) error {
	return fmt.Errorf("%s %q: %w: %w", what, name, api.ErrIdentityPending, kernel.ErrNotFound)
}

// require answers pending unless get finds the entity.
func require[T any](ctx context.Context, what, name string, get func(context.Context, string) (T, error)) error {
	_, err := get(ctx, name)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		return pending(what, name)
	case err != nil:
		return fmt.Errorf("read %s %q: %w", what, name, err)
	}
	return nil
}

func (ap Applier) writeUser(ctx context.Context, u api.FederatedUser, exists, dry bool) error {
	for _, g := range u.Groups {
		if err := require(ctx, "group", g, ap.Store.Groups().Get); err != nil {
			return err
		}
	}
	switch {
	case dry:
		return nil
	case !exists:
		return ap.Store.Users().Create(ctx, userFrom(u, model.User{})) //nolint:wrapcheck // write names the entity
	}
	have, err := ap.Store.Users().Get(ctx, u.Name)
	if err != nil {
		return err //nolint:wrapcheck // write names the entity
	}
	next := userFrom(u, have)
	if next.Status == model.UserDisabled && have.Status != model.UserDisabled {
		// As on the instance that took the write (identity.SetUserActive):
		// on the transition only, so a token an administrator here mints
		// for the disabled user afterwards stays, and in this transaction,
		// so the user is never disabled here with a token left working
		// (P22 owner decision 48). The source's own token deletions arrive
		// as changes of their own; this instance's tokens it never sees.
		if err := port.DeleteUserTokens(ctx, ap.Store.Tokens(), u.Name); err != nil {
			return err //nolint:wrapcheck // write names the entity
		}
	}
	return ap.Store.Users().Update(ctx, next) //nolint:wrapcheck // write names the entity
}

func (ap Applier) writeGroup(ctx context.Context, g api.FederatedGroup, exists, dry bool) error {
	switch {
	case dry:
		return nil
	case !exists:
		return ap.Store.Groups().Create(ctx, groupFrom(g, nil)) //nolint:wrapcheck // write names the entity
	}
	have, err := ap.Store.Groups().Get(ctx, g.Name)
	if err != nil {
		return err //nolint:wrapcheck // write names the entity
	}
	return ap.Store.Groups().Update(ctx, groupFrom(g, have.Members)) //nolint:wrapcheck // write names the entity
}

func (ap Applier) writePermission(ctx context.Context, p api.FederatedPermission, exists, dry bool) error {
	for _, rt := range slices.Sorted(maps.Keys(p.Resources)) {
		r := p.Resources[rt]
		for _, u := range slices.Sorted(maps.Keys(r.Actions.Users)) {
			if err := require(ctx, "user", u, ap.Store.Users().Get); err != nil {
				return err
			}
		}
		for _, g := range slices.Sorted(maps.Keys(r.Actions.Groups)) {
			if err := require(ctx, "group", g, ap.Store.Groups().Get); err != nil {
				return err
			}
		}
	}
	switch {
	case dry:
		return nil
	case exists:
		return ap.Store.Permissions().Update(ctx, permissionFrom(p)) //nolint:wrapcheck // write names the entity
	}
	return ap.Store.Permissions().Create(ctx, permissionFrom(p)) //nolint:wrapcheck // write names the entity
}

// writeToken stores the record as origin's: verifyJWT accepts origin's
// imported token key only for a record whose Origin is origin, so without
// it a federated token would never authenticate here.
func (ap Applier) writeToken(ctx context.Context, origin string, t api.FederatedToken, exists, dry bool) error {
	rec, err := tokenFrom(t)
	if err != nil {
		return err
	}
	rec.Origin = origin
	if rec.Identity == kernel.IdentityStored {
		sub, err := model.ParseSubject(rec.Subject)
		if err != nil {
			return fmt.Errorf("token %q: %w: %w", rec.ID, kernel.ErrInvalid, err)
		}
		if err := require(ctx, "user", sub.Name, ap.Store.Users().Get); err != nil {
			return err
		}
	}
	for _, key := range rec.ProjectKeys() {
		if err := require(ctx, "project", key, ap.Store.Projects().Get); err != nil {
			return err
		}
	}
	if dry {
		return nil
	}
	// A token binds to its projects' lifetimes on each instance: this
	// instance's projects have lifetimes of their own.
	if err := project.BindToken(ctx, ap.Store.Projects(), &rec); err != nil {
		return err //nolint:wrapcheck // write names the entity
	}
	if exists {
		have, err := ap.Store.Tokens().Get(ctx, rec.ID)
		if err != nil {
			return err //nolint:wrapcheck // write names the entity
		}
		rec.LastUsed = have.LastUsed
		if err := ap.Store.Tokens().Delete(ctx, rec.ID); err != nil {
			return err //nolint:wrapcheck // write names the entity
		}
	}
	return ap.Store.Tokens().Create(ctx, rec) //nolint:wrapcheck // write names the entity
}

// ownToken gives an equal token record that origin now owns origin's
// Origin, which the payload does not carry: an override of a record issued
// here, or one another peer sent, must verify with origin's key from now on.
func (ap Applier) ownToken(ctx context.Context, ref port.IdentityRef, origin string) error {
	if ref.Entity != api.IdentityTokens {
		return nil
	}
	rec, err := ap.Store.Tokens().Get(ctx, ref.Key)
	if err != nil {
		return fmt.Errorf("read token %q: %w", ref.Key, err)
	}
	if rec.Origin == origin {
		return nil
	}
	rec.Origin = origin
	if err := ap.Store.Tokens().Delete(ctx, rec.ID); err != nil {
		return fmt.Errorf("replace token %q: %w", ref.Key, err)
	}
	if err := ap.Store.Tokens().Create(ctx, rec); err != nil {
		return fmt.Errorf("replace token %q: %w", ref.Key, err)
	}
	return nil
}

// globalEnvironment reports whether name is a global environment here,
// built in or stored.
func (ap Applier) globalEnvironment(ctx context.Context, name string) (bool, error) {
	if model.IsBuiltinEnvironment(name) {
		return true, nil
	}
	envs, err := ap.Store.Projects().Environments(ctx, "")
	if err != nil {
		return false, fmt.Errorf("read global environments: %w", err)
	}
	return slices.ContainsFunc(envs, func(e model.Environment) bool { return e.Name == name }), nil
}

// requireEnvironments answers pending unless each of names is one of own or
// a global environment here.
func (ap Applier) requireEnvironments(ctx context.Context, names, own []string) error {
	for _, name := range names {
		if slices.Contains(own, name) {
			continue
		}
		ok, err := ap.globalEnvironment(ctx, name)
		if err != nil {
			return err
		}
		if !ok {
			return pending("environment", name)
		}
	}
	return nil
}

func (ap Applier) writeGlobalRole(ctx context.Context, r api.FederatedRole, dry bool) error {
	if err := ap.requireEnvironments(ctx, r.Environments, nil); err != nil || dry {
		return err
	}
	return ap.Store.Projects().PutRole(ctx, roleFrom("", r)) //nolint:wrapcheck // write names the entity
}

func (ap Applier) writeProject(ctx context.Context, p api.FederatedProject, exists, dry bool) error {
	for _, m := range p.Members {
		var err error
		switch model.PrincipalType(m.Type) {
		case model.PrincipalUser:
			err = require(ctx, "user", m.Name, ap.Store.Users().Get)
		case model.PrincipalGroup:
			err = require(ctx, "group", m.Name, ap.Store.Groups().Get)
		default:
			err = fmt.Errorf("project %q member type %q: %w", p.Key, m.Type, kernel.ErrInvalid)
		}
		if err != nil {
			return err
		}
	}
	for _, r := range p.Roles {
		if err := ap.requireEnvironments(ctx, r.Environments, p.Environments); err != nil {
			return err
		}
	}
	if dry {
		return nil
	}
	projects := ap.Store.Projects()
	fields := model.Project{
		Key: p.Key, DisplayName: p.DisplayName, Description: p.Description,
		AdminPrivileges: model.AdminPrivileges(p.AdminPrivileges),
	}
	if exists {
		have, err := projects.Get(ctx, p.Key)
		if err != nil {
			return err //nolint:wrapcheck // write names the entity
		}
		// Storage and its quota stay this instance's (decision 0025, the
		// access module's half).
		fields.StorageQuotaBytes, fields.SoftLimit, fields.QuotaEmail = have.StorageQuotaBytes, have.SoftLimit, have.QuotaEmail
		if err := projects.Update(ctx, fields); err != nil {
			return err //nolint:wrapcheck // write names the entity
		}
	} else if err := projects.Create(ctx, fields); err != nil {
		return err //nolint:wrapcheck // write names the entity
	}
	if err := ap.syncEnvironments(ctx, p); err != nil {
		return err
	}
	if err := ap.syncRoles(ctx, p); err != nil {
		return err
	}
	return ap.syncMembers(ctx, p)
}

func (ap Applier) syncEnvironments(ctx context.Context, p api.FederatedProject) error {
	have, err := ap.Store.Projects().Environments(ctx, p.Key)
	if err != nil {
		return err //nolint:wrapcheck // write names the entity
	}
	var names []string
	for _, e := range have {
		names = append(names, e.Name)
		if !slices.Contains(p.Environments, e.Name) {
			if err := ap.Store.Projects().DeleteEnvironment(ctx, p.Key, e.Name); err != nil {
				return err //nolint:wrapcheck // write names the entity
			}
		}
	}
	for _, name := range p.Environments {
		if slices.Contains(names, name) {
			continue
		}
		if err := ap.Store.Projects().CreateEnvironment(ctx, model.Environment{ProjectKey: p.Key, Name: name}); err != nil {
			return err //nolint:wrapcheck // write names the entity
		}
	}
	return nil
}

func (ap Applier) syncRoles(ctx context.Context, p api.FederatedProject) error {
	have, err := ap.Store.Projects().Roles(ctx, p.Key)
	if err != nil {
		return err //nolint:wrapcheck // write names the entity
	}
	for _, r := range have {
		if !slices.ContainsFunc(p.Roles, func(w api.FederatedRole) bool { return w.Name == r.Name }) {
			if err := ap.Store.Projects().DeleteRole(ctx, p.Key, r.Name); err != nil {
				return err //nolint:wrapcheck // write names the entity
			}
		}
	}
	for _, r := range p.Roles {
		if err := ap.Store.Projects().PutRole(ctx, roleFrom(p.Key, r)); err != nil {
			return err //nolint:wrapcheck // write names the entity
		}
	}
	return nil
}

func (ap Applier) syncMembers(ctx context.Context, p api.FederatedProject) error {
	for _, typ := range []model.PrincipalType{model.PrincipalGroup, model.PrincipalUser} {
		have, err := ap.Store.Projects().Members(ctx, p.Key, typ)
		if err != nil {
			return err //nolint:wrapcheck // write names the entity
		}
		for _, m := range have {
			if !slices.ContainsFunc(p.Members, func(w api.FederatedMember) bool {
				return model.PrincipalType(w.Type) == typ && w.Name == m.Name
			}) {
				if err := ap.Store.Projects().DeleteMember(ctx, p.Key, typ, m.Name); err != nil {
					return err //nolint:wrapcheck // write names the entity
				}
			}
		}
	}
	for _, m := range p.Members {
		if err := ap.Store.Projects().PutMember(ctx, model.ProjectMember{
			ProjectKey: p.Key, Type: model.PrincipalType(m.Type), Name: m.Name, Roles: slices.Clone(m.Roles),
		}); err != nil {
			return err //nolint:wrapcheck // write names the entity
		}
	}
	return nil
}

// Reconcile removes r.Origin's entities of r.Entity that r.Keep leaves out
// (api.IdentityApplier.Reconcile).
func (ap Applier) Reconcile(ctx context.Context, r api.IdentityReconcile) ([]string, error) {
	switch {
	case r.Origin == "":
		return nil, fmt.Errorf("reconcile without an origin: %w", kernel.ErrInvalid)
	case !r.Entity.Valid():
		return nil, fmt.Errorf("identity entity %q: %w", r.Entity, kernel.ErrInvalid)
	}
	keep := make(map[string]bool, len(r.Keep))
	for _, k := range r.Keep {
		keep[k] = true
	}
	var removed []string
	err := ap.Store.Tx(port.WithAppliedFrom(port.QuietIdentityChanges(ctx), r.Origin), func(ctx context.Context) error {
		keys, err := ap.Store.Origins().Keys(ctx, r.Entity, r.Origin)
		if err != nil {
			return fmt.Errorf("list %s from %s: %w", r.Entity, r.Origin, err)
		}
		for _, k := range keys {
			if keep[k] {
				continue
			}
			ref := port.IdentityRef{Entity: r.Entity, Key: k}
			have, _, err := State(ctx, ap.Store, ref)
			if err != nil {
				return err
			}
			if have.Operation == api.IdentityUpsert {
				if err := ap.remove(ctx, ref); err != nil {
					return err
				}
			}
			if err := ap.forget(ctx, ref); err != nil {
				return err
			}
			removed = append(removed, k)
		}
		return nil
	})
	if err != nil {
		return nil, err //nolint:wrapcheck // the callback names its failures
	}
	return removed, nil
}

// Keys lists the keys of origin's entities of entity
// (api.IdentityApplier.Keys).
func (ap Applier) Keys(ctx context.Context, origin string, entity api.IdentityEntity) ([]string, error) {
	if !entity.Valid() {
		return nil, fmt.Errorf("identity entity %q: %w", entity, kernel.ErrInvalid)
	}
	keys, err := ap.Store.Origins().Keys(ctx, entity, origin)
	if err != nil {
		return nil, fmt.Errorf("list %s from %s: %w", entity, origin, err)
	}
	return keys, nil
}

// Snapshot lists one page of this instance's entities of entity
// (api.IdentityApplier.Snapshot).
func (ap Applier) Snapshot(
	ctx context.Context, entity api.IdentityEntity, cursor string, limit int,
) ([]api.IdentityChange, string, error) {
	page := kernel.Page{After: cursor, Limit: limit}
	var (
		out  []api.IdentityChange
		next string
		err  error
	)
	upsert := func(key string, p api.IdentityPayload) {
		out = append(out, api.IdentityChange{Entity: entity, Key: key, Operation: api.IdentityUpsert, Payload: p})
	}
	switch entity {
	case api.IdentityUsers:
		var rows []model.User
		if rows, next, err = ap.Store.Users().List(ctx, page); err == nil {
			for _, u := range rows {
				if !api.BuiltinUser(u.Name) {
					upsert(u.Name, api.IdentityPayload{User: new(userOf(u))})
				}
			}
		}
	case api.IdentityGroups:
		var rows []model.Group
		if rows, next, err = ap.Store.Groups().List(ctx, page); err == nil {
			for _, g := range rows {
				upsert(g.Name, api.IdentityPayload{Group: new(groupOf(g))})
			}
		}
	case api.IdentityPermissions:
		var rows []model.Permission
		if rows, next, err = ap.Store.Permissions().List(ctx, page); err == nil {
			for _, p := range rows {
				upsert(p.Name, api.IdentityPayload{Permission: new(permissionOf(p))})
			}
		}
	case api.IdentityTokens:
		var rows []model.Token
		if rows, next, err = ap.Store.Tokens().List(ctx, port.TokenFilter{}, page); err == nil {
			for _, t := range rows {
				if t.Purpose == "" {
					upsert(t.ID, api.IdentityPayload{Token: new(tokenOf(t))})
				}
			}
		}
	case api.IdentityProjects, api.IdentityEnvironments:
		return ap.snapshotByKey(ctx, entity, page)
	default:
		return nil, "", fmt.Errorf("identity entity %q: %w", entity, kernel.ErrInvalid)
	}
	if err != nil {
		return nil, "", fmt.Errorf("snapshot %s: %w", entity, err)
	}
	return out, next, nil
}

// snapshotByKey pages the types whose stores list them whole, in key order:
// the page's cursor is the store kind of cursor over the last key it held.
func (ap Applier) snapshotByKey(ctx context.Context, entity api.IdentityEntity, page kernel.Page) ([]api.IdentityChange, string, error) {
	page, err := page.Normalize()
	if err != nil {
		return nil, "", fmt.Errorf("snapshot %s: %w", entity, err)
	}
	var keys []string
	projects := ap.Store.Projects()
	if entity == api.IdentityProjects {
		all, err := projects.List(ctx)
		if err != nil {
			return nil, "", fmt.Errorf("snapshot %s: %w", entity, err)
		}
		for _, p := range all {
			keys = append(keys, p.Key)
		}
	} else {
		envs, err := projects.Environments(ctx, "")
		if err != nil {
			return nil, "", fmt.Errorf("snapshot %s: %w", entity, err)
		}
		roles, err := projects.Roles(ctx, "")
		if err != nil {
			return nil, "", fmt.Errorf("snapshot %s: %w", entity, err)
		}
		for _, e := range envs {
			keys = append(keys, api.EnvironmentKey(e.Name))
		}
		for _, r := range roles {
			keys = append(keys, api.GlobalRoleKey(r.Name))
		}
	}
	after, err := page.Key(1)
	if err != nil {
		return nil, "", fmt.Errorf("snapshot %s: %w", entity, err)
	}
	slices.Sort(keys)
	start := 0
	if after != nil {
		var found bool
		if start, found = slices.BinarySearch(keys, after[0]); found {
			start++
		}
	}
	end := min(start+page.Limit, len(keys))
	var out []api.IdentityChange
	for _, k := range keys[start:end] {
		c, federable, err := State(ctx, ap.Store, port.IdentityRef{Entity: entity, Key: k})
		if err != nil {
			return nil, "", fmt.Errorf("snapshot %s: %w", entity, err)
		}
		if federable && c.Operation == api.IdentityUpsert {
			out = append(out, c)
		}
	}
	next := ""
	if end < len(keys) {
		next = kernel.Cursor(keys[end-1])
	}
	return out, next, nil
}
