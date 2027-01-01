package api

import (
	"context"
	"maps"
	"slices"

	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// Subject is who a request acts as. Groups are the groups the subject
// belongs to; the token service (#74) may instead put a token's scoped
// groups here when it mints a token for a subject that is not a user.
type Subject struct {
	Name      string
	Groups    []string
	Admin     bool
	Anonymous bool
	// Scope is the scope of the token the request carries; nil for password
	// authentication, which acts with everything the subject holds.
	Scope *kernel.Scope
	// ProjectKey and ProjectIncarnations are verified server-side token
	// boundaries, empty for a subject without a project-bound token.
	ProjectKey          string
	ProjectIncarnations map[string]string
}

// Repo identifies a permission target: a repository's key and class (local,
// remote, virtual, federated, distribution), or the fixed build-info or
// release-bundle repository of those resources. "<remote>-cache" is
// accepted for a remote's cache and resolves to the remote.
//
// Withheld says that what the repository stores may be read by no one now:
// the artifacts module sets it for a project-scoped remote whose share is
// gone, whose cached files came through that share (owner decision 5, #487).
// A Decider then holds no ActionRead on any of its artifacts for anyone, an
// administrator included, as the remote's own route refuses one; every other
// action, and the repository's visibility in listings, are as without it, so
// that the cached files can be deleted and the repository repaired.
type Repo struct {
	Key      string
	Class    string
	Withheld bool
}

// Decider answers the permission questions other modules ask about one
// request's subject, from the snapshot of the permissions taken when it was
// built (decision 0006). The access module's evaluator implements it, and an
// implementation answers exactly as that evaluator does: native applied scopes
// select user, group or explicitly delegated project roles; resource scopes
// always bound their actions. The methods only read that snapshot, so a Decider may be
// used from several goroutines. It holds only what other modules ask; the
// questions about permission documents and the subject's own grants stay on
// the evaluator, because only access's permission handlers ask them.
type Decider interface {
	// IsAdmin reports whether the subject acts as an administrator, which
	// the administrator-only endpoints require.
	IsAdmin() bool
	// Groups returns the groups the subject acts through: all of its groups,
	// or those a token scope names. The slice is the caller's to change.
	Groups() []string
	// IsRepoVisible reports whether the subject may see repo in a listing
	// and read its configuration, which a Withheld repo's files do not
	// change.
	IsRepoVisible(repo Repo) bool
	// VisibleRepos describes the repositories IsRepoVisible admits, for a
	// store to apply as a filter: for every stored repository r (a key
	// without the "-cache" suffix, which repository keys never carry),
	// VisibleRepos().Has(r) equals IsRepoVisible(r).
	VisibleRepos() RepoVisibility
	// Allows reports whether the subject holds every action in want on the
	// file at path in repo, in the rt section of the permissions. Asking for
	// no action is refused.
	// ActionRead on an artifact of a Withheld repo is never held, by this
	// method, AllowsFolder or AllowsAll.
	Allows(rt ResourceType, repo Repo, path string, want Actions) bool
	// AllowsFolder is Allows for the folder at path, which also counts as
	// permitted when a permitted path lies below it.
	AllowsFolder(rt ResourceType, repo Repo, path string, want Actions) bool
	// AllowsAll reports whether the subject holds every action in want on
	// every path below folder in repo ("" for every path of the
	// repository), whatever paths the repository holds, so that a list
	// may count and page in the store what lies there rather than asking
	// Allows of each path. True means Allows and AllowsFolder are true for
	// each such path. False says nothing about any one path, which Allows
	// then decides: it holds when some permission, and the token scope
	// that narrows it, cover the folder whole, and may be false for
	// grants that only together cover it. Asking for no action is
	// refused.
	AllowsAll(rt ResourceType, repo Repo, folder string, want Actions) bool
	// System reports whether the subject may use a system capability, an
	// area such as "info" or "metrics", with the actions in want: an
	// administrator may, anyone else only through a token's system scope
	// that covers the area and the actions.
	System(area string, want kernel.ScopeActions) bool
	// ManagesRepository checks current project administration independently of
	// content actions. class is local, remote or virtual; an unowned repository
	// requires platform administration. Granular class privileges are already
	// normalized by project administration, so a false value stays a denial.
	ManagesRepository(projectKey, class string, operation RepositoryOperation) bool
	// ManagesProject checks the current administrator role and token management
	// ceiling. An empty project key asks for platform-wide administration.
	ManagesProject(projectKey string, operation ProjectOperation) bool
	// HasProjectAdministration admits a policy collection before its owner is
	// read. ManagesProject still checks each immutable owner and token ceiling.
	HasProjectAdministration() bool
	// ManagesWebhook checks subscription administration independently of content
	// permissions. serviceURL is the configured JFrog platform URL, never the
	// webhook receiver or a request-supplied Host. Project administrators are
	// limited to their own artifact, artifact_property, docker and build domains.
	ManagesWebhook(projectKey, domain, serviceURL string, want kernel.ScopeActions) bool
	// HasWebhookAccess authorizes the collection before it is read or filtered.
	// ManagesWebhook still checks every subscription in a permitted collection.
	HasWebhookAccess(serviceURL string, want kernel.ScopeActions) bool
}

// Authorizer evaluates a principal's permissions (decision 0006), once for a
// request in the middleware and again for a principal the middleware did not
// see, such as the caller of queued work. Each call reads the permissions
// and groups through ctx, so a call inside a store transaction takes part in
// it. On error each call returns a nil Decider.
type Authorizer interface {
	// Authorize evaluates p's permissions, with the anonymous user's grants
	// applying only while anonymousEnabled holds. It returns p with Admin
	// and Groups set to what the evaluation decided (a token scope can
	// remove the admin flag and narrow the groups, and a group with admin
	// privileges makes a member an administrator) and the Decider that
	// answers every permission question for it; the two belong together in
	// the request's context (WithCaller). A store error is wrapped as "auth:
	// permissions: %w", and the principal returned with it is the zero
	// value.
	Authorize(
		ctx context.Context,
		p kernel.Principal,
		anonymousEnabled bool,
	) (kernel.Principal, Decider, error)
	// For evaluates p's permissions for a caller that holds no decider for
	// it, reading the anonymous access setting first; a setting that was
	// never written counts as off. It wraps an error reading the setting as
	// "anonymous access setting: %w" and an error evaluating as "evaluate
	// permissions: %w".
	For(ctx context.Context, p kernel.Principal) (Decider, error)
	// Decide evaluates s, a subject that no request authenticated, such as
	// the user a signed upload names, with the anonymous user's grants
	// applying only while anonymousEnabled holds. Its error is the
	// evaluator's, unwrapped, for the caller to wrap.
	Decide(ctx context.Context, s Subject, anonymousEnabled bool) (Decider, error)
	// ManagesResources reports whether the subject d answers for holds the
	// Manage Resources role under its token scope, which lets it read every
	// repository's configuration whole (decision 0006). It reads the
	// subject's user and groups through ctx. An administrator does not hold
	// the role by being one.
	ManagesResources(ctx context.Context, d Decider) (bool, error)
}

// SubjectOf returns p as the permission evaluator starts from it: the user's
// own admin flag and groups, and the token's scope when a token
// authenticated p. It is here rather than in access core because other
// modules build the subject of a remote read from the request's principal
// and may import only this package. The groups never alias p's.
func SubjectOf(p kernel.Principal) Subject {
	s := Subject{
		Name: p.Name, Groups: slices.Clone(p.Groups), Admin: p.Admin, Anonymous: p.Anonymous,
	}
	if p.IsTokenAuthenticated {
		s.ProjectKey, s.ProjectIncarnations = p.TokenProject, maps.Clone(p.ProjectIncarnations)
		sc := p.Scope
		s.Scope = &sc
		// A groups scope acts through the groups it names whether or not
		// the user belongs to them (#79 decides who may mint such a token);
		// the evaluator keeps only named groups that the subject has, so
		// they are added here.
		for _, e := range sc.Entries {
			if e.Kind == kernel.ScopeGroups {
				s.Groups = append(s.Groups, e.Names...)
			}
		}
		slices.Sort(s.Groups)
		s.Groups = slices.Compact(s.Groups)
	}
	return s
}
