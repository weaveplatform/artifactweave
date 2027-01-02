// Package authz evaluates Artifactory's permission model (decision 0006)
// for one subject: the admin flag, the union of grants to a user and its
// groups, permission targets with Ant include and exclude patterns, the
// anonymous user, and token scopes, which only ever remove actions but for
// applied-permissions/admin, an administrator's token whatever its subject.
//
// # Role
//
// access module, core layer: the native permission evaluator, which checks
// permission targets, token scopes and the admin rules for one subject. It
// is a library: the authenticator and the access handlers build a Decider
// per request with New and ask it questions. Other modules reach it only
// as the access/api Decider (AsAPI), which holds the questions they ask;
// the questions about permission documents and the subject's own grants
// (Holds, Grantable, Self and ManagesResources) and the evaluator's
// building blocks (Actions and RepoConfig) stay on the concrete Decider,
// which only access code imports. The package imports the standard
// library, the kernel and kernel/antpath, the module's api, core/model and
// core/port, and artifacts/api/repo for ResolveKey alone, which maps a
// remote repository's cache key to the repository a target names.
//
// # Inputs
//
//   - New: Sources (the permission and group stores, read once, and the
//     anonymous access setting) and the accessapi.Subject the request acts
//     as, with the scope of the token it carries, if any.
//   - ManagesResources: the user and group stores, whose role flags it
//     reads.
//   - FromAPI: an accessapi.Decider to get the evaluator back from.
//
// # Outputs
//
//   - *Decider, from New: the answers for one subject from one snapshot of
//     the permissions. VisibleRepos describes the repositories
//     IsRepoVisible admits as an accessapi.RepoVisibility, which a listing's
//     store applies as a filter.
//   - AsAPI: the Decider as an accessapi.Decider, and FromAPI, the
//     evaluator behind one.
//   - TargetAllows: whether a permission target's include and exclude
//     patterns admit a path.
//   - Identities: Snapshot, the guarded read transaction an evaluation runs in,
//     and Identity, the refresh of a verified principal from its stored
//     user, which refuses a disabled or deleted user with
//     kernel.ErrBadCredentials and gives a transient principal the
//     authenticator's groups.
//
// # Invariants
//
//   - A token scope only removes actions: a scoped subject is never allowed
//     what the same subject without the scope is refused, except that
//     applied-permissions/admin acts as an administrator (decision 0005).
//   - New reads the permissions once, and the Decider answers from that
//     snapshot without writing, so one Decider may serve several goroutines
//     and a permission change applies from the next request's Decider.
//   - A permission target naming a key no repository has matches nothing.
//     Deleting a repository removes its key from every target
//     (permission.ForgetRepository), so only a permission a federation peer
//     sends still names one. A request for "<remote>-cache" is judged as its
//     remote, and a target "<remote>-cache" covers the remote, as 7.x
//     aliases the two spellings for a remote only.
//   - Every error starts "authz: " and names the read that failed: the
//     subject's permissions, a user or a group.
//   - VisibleRepos().Has(r) equals IsRepoVisible(r) for every stored
//     repository r: a listing filtered in its store shows exactly what one
//     that asked about each repository showed.
//
// # References
//
//   - Decision 0005: docs/research/decisions/0005-authentication-and-tokens.md
//     (token scopes only narrow).
//   - Decision 0006: docs/research/decisions/0006-authorization-native-permission-model.md.
//   - Decision 0043: docs/research/decisions/0043-api-reliability.md,
//     "Paging classes and the next pointer" (the store applies the
//     caller's visibility).
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md
//     ("Public types and published api surface": Decider is an interface in
//     access/api; "Names the migration introduces", which lists AsAPI and
//     FromAPI).
//   - Target layout: docs/research/architecture-options/5-modular-monolith.md,
//     "Full package tree" (access core, authz in "Full package tree"), "Access
//     and identity" (authz.go with Decider and New) and "Package mapping" (the
//     package mapping row).
//   - Plan: docs/implementation/plan.md#p4-identity-and-authorization and
//     #p9d-modular-monolith-migration, epic ACC
//     (https://github.com/weaveplatform/artifactweave/issues/940).
//   - https://github.com/weaveplatform/artifactweave/issues/1063
//
// # Status
//
// Implemented P4: the evaluator with token scopes and the permission wire
// forms (pull request 92). Later changes limited a MANAGE holder's grants
// to the actions it holds (pull request 435), aligned the admin scope with
// 7.x (pull request 449), refused a MANAGE holder's changes to its own
// entries (pull request 459) and added the Manage Resources role (pull
// request 470). Moved here in P9d, which added AsAPI and FromAPI (pull
// request 1127). #1408 added VisibleRepos, so Get Repositories counts and
// pages what the caller sees in its store query (decision 0043). The
// request path's identity refresh and its snapshot (identity.go) moved here
// from the module root (DRIFT-03f).
//
// # Testing
//
//   - authz_test.go: TestUnitEvaluation (every evaluation rule over one
//     permission world, with and without token scopes),
//     TestUnitScopedConfigurationAndSystem, TestUnitScopeLettersMapToActions,
//     TestUnitNewReportsStoreFailures, TestUnitWireFormsEvaluateAlike,
//     TestUnitRepoVisibleAndGroups, TestUnitTargetAllows, TestUnitHolds,
//     TestUnitGrantable, TestUnitSelf and TestUnitManagesResources.
//   - api_test.go: TestUnitAsAPIAndFromAPI (the access/api view answers as
//     the evaluator does, and a nil or foreign Decider converts to nothing).
//   - withheld_test.go: TestUnitWithheldRepositoryIsReadByNoOne (no grant
//     and no administrator reads an artifact of a withheld repository; every
//     other right stays).
//   - visibility_test.go: TestUnitVisibleReposDescribesIsRepoVisible (over a
//     matrix of subjects, token scopes and repositories, the set
//     VisibleRepos describes holds exactly what IsRepoVisible admits).
//   - username_test.go: TestUnitUsernameFolds (a subject named in another
//     case holds the grants of its folded name, #1432).
//   - identity_test.go: TestUnitIdentityRefresh (which principals are read
//     again, the refusals, the transient groups and the error texts) and
//     TestUnitIdentitySnapshot (the guard before the evaluation).
//
// The tests build the permission world on the access module's in-memory
// adapter.
package authz
