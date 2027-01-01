package authz

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/model"
	"github.com/weaveplatform/artifactweave/internal/access/core/port"
	artifactsapi "github.com/weaveplatform/artifactweave/internal/artifacts/api"
	artrepo "github.com/weaveplatform/artifactweave/internal/artifacts/api/repo"
	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/kernel/antpath"
)

// Sources is what New reads once per request: the permissions that apply
// to the subject and the groups it acts through, which may grant admin
// privileges. New calls each store in the caller's context, so the reads
// join the caller's transaction, if there is one.
type Sources struct {
	Permissions port.PermissionStore
	Groups      port.GroupStore
	// Users supplies current platform management flags. Nil is an evaluator
	// embedded without those administrative capabilities.
	Users port.UserStore
	// AnonymousEnabled is the security.anonymous_access setting; the
	// anonymous user's grants apply only while it is on.
	AnonymousEnabled bool
	// Projects and Roles resolve current memberships and role definitions.
	// Repositories supplies the canonical, secret-free ownership/environment
	// projection. Publication callers take the project guard before identity
	// or artifact locks and retain their transaction through the mutation.
	Projects     port.ProjectStore
	Roles        RoleResolver
	Repositories artifactsapi.ProjectRepositoryReader
}

type rule struct {
	target  string
	include []antpath.Pattern
	exclude []antpath.Pattern
	actions accessapi.Actions
}

// Decider answers permission questions for one subject from one snapshot
// of the permissions. Its methods only read that snapshot, so one Decider
// may be used from several goroutines. The zero Decider holds no action and
// is no administrator.
type Decider struct {
	// isAdmin: the subject acts as an administrator (admin-only endpoints).
	// hasEveryAction: the subject holds every action on content, which an admin keeps
	// under a token scoped to resources while losing admin endpoints.
	isAdmin        bool
	hasEveryAction bool
	rules          map[accessapi.ResourceType][]rule
	// hasAppliedPermissions is false when a token scope grants no applied permissions
	// (resource scopes only), so only its artifact entries can grant.
	hasAppliedPermissions bool
	// filter, when set, limits artifact actions to what the scope's
	// artifact entries allow; builds, when set, limits build actions to
	// what its build entries allow.
	filter []kernel.ScopeEntry
	builds []kernel.ScopeEntry
	scope  *kernel.Scope
	// user and groups are the identities the subject's grants are read
	// for, after a token scope narrowed them: user is empty when the scope
	// does not act as the user, and groups are those it acts through. user
	// and self are folded (model.FoldUsername), as the user keys of every
	// stored grant are, so a transient user's mixed-case name matches them.
	user   string
	groups []string
	// self and member are who the subject is, whatever a token scope
	// narrowed it to act as: its user name, and the groups it belongs to or
	// a groups scope acts through.
	self   string
	member []string
	// projectLimit is nil for an unbound credential; a non-nil empty map is
	// a project token that reaches no current repository.
	projectLimit   map[string]bool
	sharedReadOnly map[string]bool
	repoAdmins     map[string]model.AdminPrivileges
	projectAdmins  map[string]bool
	webhookManager bool
	tokenProject   string
	anonymous      bool
	// infoListsRepos: a system:info:r scope lists every repository, which it
	// does only for a token of an administrator.
	infoListsRepos bool
}

// New reads the permissions that apply to s and returns its Decider. An
// anonymous subject while anonymous access is off gets the zero Decider,
// without a read. A group of s that no longer exists grants nothing; any
// other failure to read a group or the permissions is returned, wrapped,
// with no Decider.
func New(ctx context.Context, src Sources, s accessapi.Subject) (*Decider, error) {
	if s.Anonymous && !src.AnonymousEnabled {
		return &Decider{}, nil
	}
	current, err := currentProjectToken(ctx, src.Projects, s)
	if err != nil {
		return nil, err
	}
	if !current {
		if src.Projects != nil {
			// Management read-scope helpers also inspect the verified subject;
			// an empty content decider alone cannot revoke an ended token.
			return nil, fmt.Errorf("authz: project token lifetime ended: %w", kernel.ErrBadCredentials)
		}
		return &Decider{}, nil
	}
	sc := analyse(s.Scope)
	d := &Decider{
		hasAppliedPermissions: sc.hasAppliedPermissions,
		scope:                 s.Scope,
		rules:                 map[accessapi.ResourceType][]rule{},
		self:                  model.FoldUsername(s.Name),
		member:                slices.Clone(s.Groups),
		tokenProject:          s.ProjectKey,
		anonymous:             s.Anonymous,
	}
	if sc.hasArtifactFilter {
		d.filter = sc.artifact
		if d.filter == nil {
			// Resource entries alone, none of them for artifacts: a build
			// or repo scope reaches no artifact.
			d.filter = []kernel.ScopeEntry{}
		}
	}
	d.builds = sc.build
	groups := sc.groups(s.Groups)
	d.groups = groups
	user := ""
	if sc.canUseUserGrants {
		user = model.FoldUsername(s.Name)
	}
	viaGroup, err := groupAdmin(ctx, src.Groups, groups)
	if err != nil {
		return nil, err
	}
	d.user = user
	d.hasEveryAction = (sc.canUseUserGrants && s.Admin) || viaGroup || sc.isAdmin
	d.isAdmin = sc.isAdmin ||
		sc.hasAppliedPermissions && ((s.Admin && sc.canActAsAdmin) || viaGroup)
	perms, err := src.Permissions.ForPrincipal(ctx, user, groups)
	if err != nil {
		return nil, fmt.Errorf("authz: permissions of %s: %w", s.Name, err)
	}
	for _, p := range perms {
		for rt, res := range p.Resources {
			held := heldBy(res.Actions, user, groups)
			if held == 0 {
				continue
			}
			for target, t := range res.Targets {
				d.rules[rt] = append(d.rules[rt], rule{
					target:  target,
					include: compileAll(t.Include, "**"),
					exclude: compileAll(t.Exclude, ""),
					actions: held,
				})
			}
		}
	}
	if err := d.projectRoles(ctx, src, s, sc); err != nil {
		return nil, err
	}
	if err := d.managementFlags(ctx, src); err != nil {
		return nil, err
	}
	if !d.isAdmin && d.System("info", kernel.ScopeRead) {
		// A system scope narrows d.groups away, so the subject's own groups
		// tell whether it is an administrator.
		d.infoListsRepos = s.Admin
		if !s.Admin {
			if d.infoListsRepos, err = groupAdmin(ctx, src.Groups, s.Groups); err != nil {
				return nil, err
			}
		}
	}
	return d, nil
}

// IsAdmin reports whether the subject acts as an administrator.
func (d *Decider) IsAdmin() bool { return d.isAdmin }

// Groups returns the groups the subject acts through: all of its groups, or
// those a token scope names.
func (d *Decider) Groups() []string { return slices.Clone(d.groups) }

// IsRepoVisible reports whether the subject may see repo in a listing and read
// its configuration (decision 0006). An administrator sees everything. A
// token scope with repo entries sees exactly the repositories they name.
// Otherwise the subject sees a repository it may read anywhere in, and an
// administrator's token every repository through the system:info:r scope. The
// same token of anyone else lists none, as on 7.184.0: the scope opens the
// system's information and no repository.
func (d *Decider) IsRepoVisible(repo accessapi.Repo) bool {
	// Withheld files hide no repository: its configuration stays there to be
	// listed and repaired, as VisibleRepos, which knows only keys and classes,
	// answers too.
	repo.Withheld = false
	if !d.inProject(repo.Key) {
		return false
	}
	if d.isAdmin {
		return true
	}
	if d.scope != nil {
		for _, e := range d.scope.Entries {
			if e.Kind == kernel.ScopeRepo {
				return d.RepoConfig(repo.Key)
			}
		}
	}
	return d.AllowsFolder(accessapi.ResourceArtifact, repo, "", accessapi.ActionRead) ||
		d.infoListsRepos
}

// VisibleRepos describes the repositories IsRepoVisible admits, step by step
// as it decides, so a listing's store can filter by it: an administrator's
// and its system:info:r token's are every repository; repo entries' are the
// keys they name with read; otherwise the repositories a read rule's target
// covers at the root, narrowed by a token's artifact entries. Every rule
// grants the same root folder in every repository it covers, because its
// include and exclude patterns name paths, not repositories, so each one
// contributes its whole target.
func (d *Decider) VisibleRepos() accessapi.RepoVisibility {
	out := d.visibleRepos()
	if d.projectLimit != nil {
		var boundary accessapi.RepoSet
		for key := range d.projectLimit {
			boundary.Keys = append(boundary.Keys, key)
		}
		out = append(out, compact(boundary))
	}
	return out
}

func (d *Decider) visibleRepos() accessapi.RepoVisibility {
	if d.isAdmin {
		return nil
	}
	if d.scope != nil && slices.ContainsFunc(d.scope.Entries, func(e kernel.ScopeEntry) bool {
		return e.Kind == kernel.ScopeRepo
	}) {
		var s accessapi.RepoSet
		for _, e := range d.scope.Entries {
			if e.Kind == kernel.ScopeRepo && e.Actions.Covers(kernel.ScopeRead) {
				s = withTarget(s, e.Target)
			}
		}
		return accessapi.RepoVisibility{compact(s)}
	}
	if d.infoListsRepos {
		return nil
	}
	var out accessapi.RepoVisibility
	if !d.hasEveryAction {
		var s accessapi.RepoSet
		for _, r := range d.rules[accessapi.ResourceArtifact] {
			if !r.actions.Has(accessapi.ActionRead) || !r.allows("", true) {
				continue
			}
			switch r.target {
			case accessapi.TargetAny:
				s.Every = true
			case accessapi.TargetAnyLocal:
				s.Classes = append(s.Classes, string(artrepo.Local), string(artrepo.Federated))
			case accessapi.TargetAnyRemote:
				s.Classes = append(s.Classes, string(artrepo.Remote))
			case accessapi.TargetAnyDistribution:
				s.Classes = append(s.Classes, "distribution")
			default:
				s.Keys = append(s.Keys, r.target)
				if remote, ok := strings.CutSuffix(r.target, model.RemoteCacheSuffix); ok && remote != "" {
					s.RemoteKeys = append(s.RemoteKeys, remote)
				}
			}
		}
		out = append(out, compact(s))
	}
	if d.filter != nil {
		var s accessapi.RepoSet
		for _, e := range d.filter {
			if !toActions(e.Actions).Has(accessapi.ActionRead) || !scopePathReaches(e.Path) {
				continue
			}
			s = withTarget(s, e.Target)
		}
		out = append(out, compact(s))
	}
	return slices.DeleteFunc(out, func(s accessapi.RepoSet) bool { return s.Every })
}

// withTarget adds a token entry's target to s: "*" names every repository,
// anything else one key.
func withTarget(s accessapi.RepoSet, target string) accessapi.RepoSet {
	if target == "*" {
		s.Every = true
	} else {
		s.Keys = append(s.Keys, target)
	}
	return s
}

// scopePathReaches reports whether a token entry's path pattern admits a
// repository's root folder, as scopeActions asks it for the root.
func scopePathReaches(path string) bool {
	if path == "" {
		return true
	}
	p := antpath.CompilePattern(path)
	return p.Match("") || p.MatchBelow("")
}

// compact sorts a set's classes and keys and drops repeats, so a store's
// filter names each once however many rules name it.
func compact(s accessapi.RepoSet) accessapi.RepoSet {
	slices.Sort(s.Classes)
	slices.Sort(s.Keys)
	slices.Sort(s.RemoteKeys)
	s.Classes, s.Keys, s.RemoteKeys = slices.Compact(s.Classes), slices.Compact(s.Keys), slices.Compact(s.RemoteKeys)
	return s
}

// Holds reports whether g grants every action in want to the subject,
// directly or through a group it acts as. It answers questions about a
// permission document itself (who may manage it), not about content, which
// only the permission handlers ask, so accessapi.Decider leaves it out.
func (d *Decider) Holds(g model.Grants, want accessapi.Actions) bool {
	return heldBy(g, d.user, d.groups).Has(want)
}

// Grantable returns the actions the subject may grant or revoke in a
// permission section whose grants are g. An administrator may change any.
// A holder of MANAGE in g may change only the other actions it holds in g:
// Artifactory 7.x's documented default exclude-manage rule, without which a
// holder could hand out rights it lacks, or appoint and remove other
// managers. 7.161.26's open v2 handler does not enforce it; it is kept on
// purpose (decision 0006). Anyone else may change none, so a holder of MANAGE in
// one section changes nothing in another. Only the permission service asks
// it, so accessapi.Decider leaves it out.
func (d *Decider) Grantable(g model.Grants) accessapi.Actions {
	if d.isAdmin {
		return allActions
	}
	held := heldBy(g, d.user, d.groups)
	if !held.Has(accessapi.ActionManage) {
		return 0
	}
	return held &^ accessapi.ActionManage
}

// Self returns the user the subject is and the groups it belongs to or acts
// through, whose entries in a permission are its own (decision 0006). A
// token scope does not narrow them: a token that acts only through a group
// is still its user's, so editing the user's entry with it is still a
// holder editing its own grants. Only the permission service asks it, so
// accessapi.Decider leaves it out.
func (d *Decider) Self() (user string, groups []string) {
	return d.self, slices.Clone(d.member)
}

// Actions returns every action the subject holds on path in repo's
// resource. folder is true for a folder, which is also visible when a
// permitted path lies below it. Allows and AllowsFolder are built on it;
// accessapi.Decider leaves it out because other modules ask for the
// actions they need, never for the whole set.
func (d *Decider) Actions(
	rt accessapi.ResourceType,
	repo accessapi.Repo,
	path string,
	folder bool,
) accessapi.Actions {
	if !d.inProject(repo.Key) {
		return 0
	}
	var have accessapi.Actions
	if d.hasEveryAction {
		have = allActions
	} else {
		for _, r := range d.rules[rt] {
			if covers(r.target, repo) && r.allows(path, folder) {
				have |= r.actions
			}
		}
	}
	switch {
	case rt == accessapi.ResourceArtifact && d.filter != nil:
		have &= scopeActions(d.filter, repo, path, folder)
	case rt == accessapi.ResourceBuild && d.builds != nil:
		have &= scopeActions(d.builds, repo, path, folder)
	case rt != accessapi.ResourceArtifact && !d.hasAppliedPermissions:
		have = 0
	}
	return have & d.sharingCeiling(repo.Key) &^ withheld(rt, repo)
}

// withheld is the actions no subject holds on repo's rt resource whatever
// its permissions: reading the artifacts of a Withheld repository. It comes
// after every grant, an administrator's too.
func withheld(rt accessapi.ResourceType, repo accessapi.Repo) accessapi.Actions {
	if rt == accessapi.ResourceArtifact && repo.Withheld {
		return accessapi.ActionRead
	}
	return 0
}

// Allows reports whether the subject holds every action in want on a file
// at path.
func (d *Decider) Allows(
	rt accessapi.ResourceType,
	repo accessapi.Repo,
	path string,
	want accessapi.Actions,
) bool {
	return want != 0 && d.Actions(rt, repo, path, false).Has(want)
}

// AllowsFolder is Allows for a folder.
func (d *Decider) AllowsFolder(
	rt accessapi.ResourceType,
	repo accessapi.Repo,
	path string,
	want accessapi.Actions,
) bool {
	return want != 0 && d.Actions(rt, repo, path, true).Has(want)
}

// AllowsAll reports whether the subject holds every action in want on
// every path below folder (accessapi.Decider.AllowsAll). It takes the
// actions of each rule whose include patterns match every path below the
// folder and none of whose exclude patterns can match one, and narrows them
// by the token scope's entries that cover the folder the same way, so each
// action it counts holds at each path below the folder, as Actions would
// find it there.
func (d *Decider) AllowsAll(
	rt accessapi.ResourceType,
	repo accessapi.Repo,
	folder string,
	want accessapi.Actions,
) bool {
	if want == 0 || !d.inProject(repo.Key) {
		return false
	}
	var have accessapi.Actions
	if d.hasEveryAction {
		have = allActions
	} else {
		for _, r := range d.rules[rt] {
			if covers(r.target, repo) && r.allowsAll(folder) {
				have |= r.actions
			}
		}
	}
	switch {
	case rt == accessapi.ResourceArtifact && d.filter != nil:
		have &= scopeActionsAll(d.filter, repo, folder)
	case rt == accessapi.ResourceBuild && d.builds != nil:
		have &= scopeActionsAll(d.builds, repo, folder)
	case rt != accessapi.ResourceArtifact && !d.hasAppliedPermissions:
		have = 0
	}
	return (have & d.sharingCeiling(repo.Key) &^ withheld(rt, repo)).Has(want)
}

// RepoConfig reports whether a token scope lets the subject read a
// repository's configuration. Without a scope, or with applied permissions
// and no repo entries, the permissions alone decide; repo entries
// (repo:<key>:r) narrow that to the repositories they name.
// accessapi.Decider leaves it out because other modules ask
// IsRepoVisible, which applies it with the permissions.
func (d *Decider) RepoConfig(key string) bool {
	if !d.inProject(key) {
		return false
	}
	if d.isAdmin || d.scope == nil {
		return true
	}
	var named bool
	for _, e := range d.scope.Entries {
		if e.Kind != kernel.ScopeRepo {
			continue
		}
		named = true
		if (e.Target == "*" || e.Target == key) && e.Actions.Covers(kernel.ScopeRead) {
			return true
		}
	}
	return !named && d.hasAppliedPermissions
}

// System reports whether the subject may use a system capability (an area
// such as "info", "metrics" or "identities"): administrators may; anyone
// else only through a token's system scope covering the area and actions.
func (d *Decider) System(area string, want kernel.ScopeActions) bool {
	if d.projectLimit != nil {
		return false
	}
	if d.isAdmin {
		return true
	}
	if d.scope == nil {
		return false
	}
	for _, e := range d.scope.Entries {
		if e.Kind == kernel.ScopeSystem && areaCovers(e.Target, area) && e.Actions.Covers(want) {
			return true
		}
	}
	return false
}

// ManagesResources reports whether the subject holds the Manage Resources
// role (the user's resources_manager, a group's manage_resources), which
// lets it read every repository's configuration (decision 0006). The role
// follows the identities the subject acts as, as a group's admin privileges
// do: the user's own flag needs a scope that keeps the user, a group's a
// scope that keeps the group, and a scope of resource entries alone keeps
// neither.
// The flags are read here, not in New, because only the repository
// configuration reads ask, which is also why accessapi.Decider leaves it
// out and accessapi.Authorizer answers it.
func (d *Decider) ManagesResources(
	ctx context.Context,
	users port.UserStore,
	groups port.GroupStore,
) (bool, error) {
	if !d.hasAppliedPermissions {
		return false, nil
	}
	if d.user != "" {
		u, err := users.Get(ctx, d.user)
		switch {
		case err == nil && u.Roles.ResourcesManager:
			return true, nil
		case err != nil && !errors.Is(err, kernel.ErrNotFound):
			// A transient user from an OIDC token is not stored; it has no
			// flag of its own.
			return false, fmt.Errorf("authz: user %s: %w", d.user, err)
		}
	}
	for _, name := range d.groups {
		g, err := groups.Get(ctx, name)
		if errors.Is(err, kernel.ErrNotFound) {
			continue
		}
		if err != nil {
			return false, fmt.Errorf("authz: group %s: %w", name, err)
		}
		if g.Roles.ResourcesManager {
			return true, nil
		}
	}
	return false, nil
}

const allActions = accessapi.ActionRead | accessapi.ActionAnnotate | accessapi.ActionWrite |
	accessapi.ActionDelete | accessapi.ActionManage | accessapi.ActionScan | accessapi.ActionExecute

func (r rule) allows(path string, folder bool) bool {
	for _, x := range r.exclude {
		if x.Match(path) {
			return false
		}
	}
	for _, in := range r.include {
		if in.Match(path) || (folder && in.MatchBelow(path)) {
			return true
		}
	}
	return false
}

// allowsAll reports whether r allows every path below folder: one of its
// include patterns matches each, and none of its exclude patterns can
// match one.
func (r rule) allowsAll(folder string) bool {
	for _, x := range r.exclude {
		if x.MatchBelow(folder) {
			return false
		}
	}
	for _, in := range r.include {
		if in.MatchAllBelow(folder) {
			return true
		}
	}
	return false
}

// covers reports whether a permission target names repo. A request for a
// remote's "<key>-cache" is judged as the remote. A target naming a key no
// repository has matches nothing: deleting a repository removes its key
// from every target (permission.ForgetRepository, as 7.161.26's
// RepositoryServiceImpl.deleteRepoFromAllRelatedRepoAcls does), so only a
// permission a federation peer sends can still name one.
func covers(target string, repo accessapi.Repo) bool {
	key, cached := artrepo.ResolveKey(repo.Key)
	class := repo.Class
	if cached {
		class = "remote"
	}
	return model.MatchesRepository(target, key, class)
}

// TargetAllows reports whether a permission target's include and exclude
// patterns admit path, a folder admitting what lies below it.
func TargetAllows(t model.Target, path string, folder bool) bool {
	return rule{include: compileAll(t.Include, "**"), exclude: compileAll(t.Exclude, "")}.
		allows(path, folder)
}

func compileAll(patterns []string, fallback string) []antpath.Pattern {
	var out []antpath.Pattern
	for _, p := range patterns {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, antpath.CompilePattern(p))
		}
	}
	// An empty include list means everything, Artifactory's default; an
	// empty exclude list excludes nothing.
	if out == nil && fallback != "" {
		out = []antpath.Pattern{antpath.CompilePattern(fallback)}
	}
	return out
}

func heldBy(g model.Grants, user string, groups []string) accessapi.Actions {
	var a accessapi.Actions
	if user != "" {
		a = g.Users[user]
	}
	for _, name := range groups {
		a |= g.Groups[name]
	}
	return a
}

func groupAdmin(ctx context.Context, gs port.GroupStore, groups []string) (bool, error) {
	for _, name := range groups {
		g, err := gs.Get(ctx, name)
		if errors.Is(err, kernel.ErrNotFound) {
			// A membership can outlive its group; it grants nothing.
			continue
		}
		if err != nil {
			return false, fmt.Errorf("authz: group %s: %w", name, err)
		}
		if g.AdminPrivileges {
			return true, nil
		}
	}
	return false, nil
}

// scopeShape is what a token scope does to a subject's permissions.
type scopeShape struct {
	// canUseUserGrants: the subject's own grants apply (applied-permissions/user or
	// admin, no scope at all, or a scope of resource entries only).
	canUseUserGrants bool
	// canActAsAdmin: the subject's own admin flag survives the scope.
	canActAsAdmin bool
	// isAdmin: applied-permissions/admin, which makes the token an
	// administrator's whatever its subject, even a user that does not exist
	// (create-scoped-token). Only an administrator may mint it, so it grants
	// nothing its issuer lacked.
	isAdmin bool
	// hasAppliedPermissions: applied permissions exist, so resources other than artifacts
	// and builds are reachable; false for a scope of resource entries
	// only, where only artifact entries reach artifacts and build entries
	// builds.
	hasAppliedPermissions bool
	// named: the groups a groups scope names; canUseAllGroups selects the subject's groups.
	named             []string
	canUseAllGroups   bool
	hasArtifactFilter bool
	artifact          []kernel.ScopeEntry
	build             []kernel.ScopeEntry
}

func analyse(s *kernel.Scope) scopeShape {
	if s == nil {
		return scopeShape{
			canUseUserGrants:      true,
			canActAsAdmin:         true,
			hasAppliedPermissions: true,
			canUseAllGroups:       true,
		}
	}
	var sh scopeShape
	var applied bool
	for _, e := range s.Entries {
		switch e.Kind {
		case kernel.ScopeUser:
			sh.canUseUserGrants, sh.canActAsAdmin, sh.canUseAllGroups, applied = true, true, true, true
		case kernel.ScopeAdmin:
			sh.canUseUserGrants, sh.canActAsAdmin, sh.canUseAllGroups, applied = true, true, true, true
			sh.isAdmin = true
		case kernel.ScopeGroups:
			sh.named = append(sh.named, e.Names...)
			applied = true
		case kernel.ScopeRoles:
			// Named project definitions are resolved independently of native
			// user/group grants, then narrowed by resource entries as usual.
			applied = true
		case kernel.ScopeArtifact:
			sh.artifact = append(sh.artifact, e)
		case kernel.ScopeBuild:
			sh.build = append(sh.build, e)
		}
	}
	sh.hasAppliedPermissions = applied
	if !applied {
		// Resource entries alone intersect the subject's own permissions
		// (research 05): only artifact entries reach artifacts, and only
		// build entries builds.
		sh.canUseUserGrants, sh.canUseAllGroups, sh.hasArtifactFilter = true, true, true
	}
	if len(sh.artifact) > 0 {
		sh.hasArtifactFilter = true
	}
	return sh
}

// groups returns the groups whose grants apply: all of the subject's, or
// the scope's named groups the subject belongs to, because a scope only
// narrows.
func (sh scopeShape) groups(member []string) []string {
	if sh.canUseAllGroups {
		return member
	}
	var out []string
	for _, g := range member {
		if slices.Contains(sh.named, g) {
			out = append(out, g)
		}
	}
	return out
}

var scopeLetterActions = []struct {
	scope   kernel.ScopeActions
	actions accessapi.Actions
}{
	{kernel.ScopeRead, accessapi.ActionRead},
	{kernel.ScopeWrite, accessapi.ActionWrite},
	{kernel.ScopeDelete, accessapi.ActionDelete},
	{kernel.ScopeAnnotate, accessapi.ActionAnnotate},
	{kernel.ScopeExecute, accessapi.ActionExecute},
	{kernel.ScopeScan, accessapi.ActionScan},
	{kernel.ScopeManage, accessapi.ActionManage},
}

func toActions(s kernel.ScopeActions) accessapi.Actions {
	if s.Covers(kernel.ScopeAll) {
		return allActions
	}
	var a accessapi.Actions
	for _, m := range scopeLetterActions {
		if s&m.scope != 0 {
			a |= m.actions
		}
	}
	return a
}

// scopeActions is what a token's artifact or build entries allow at path in
// repo.
func scopeActions(
	entries []kernel.ScopeEntry,
	repo accessapi.Repo,
	path string,
	folder bool,
) accessapi.Actions {
	key, _ := artrepo.ResolveKey(repo.Key)
	var a accessapi.Actions
	for _, e := range entries {
		if e.Target != "*" && e.Target != key {
			continue
		}
		if e.Path != "" {
			p := antpath.CompilePattern(e.Path)
			if !p.Match(path) && (!folder || !p.MatchBelow(path)) {
				continue
			}
		}
		a |= toActions(e.Actions)
	}
	return a
}

// scopeActionsAll is what a token's artifact or build entries allow at
// every path below folder in repo: the actions of each entry for the
// repository whose path, if it has one, matches every such path.
func scopeActionsAll(
	entries []kernel.ScopeEntry,
	repo accessapi.Repo,
	folder string,
) accessapi.Actions {
	key, _ := artrepo.ResolveKey(repo.Key)
	var a accessapi.Actions
	for _, e := range entries {
		if e.Target != "*" && e.Target != key {
			continue
		}
		if e.Path != "" && !antpath.CompilePattern(e.Path).MatchAllBelow(folder) {
			continue
		}
		a |= toActions(e.Actions)
	}
	return a
}

func areaCovers(parent, child string) bool {
	return parent == child || strings.HasPrefix(child, parent+"/")
}
