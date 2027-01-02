// Package project manages project lifecycle, environments, roles and membership.
//
// # Role
//
// access module, core layer.
//
// # Inputs
//
// Service takes the access port.Store and caller contexts, with
// artifacts/api.Repositories for lifecycle and environment-reference changes.
// Its caller supplies the project key and checks current administration
// privileges in the same transaction before publication. It has no HTTP
// dependency and does not turn a management scope into artifact access.
//
// # Outputs
//
// Role discovery combines current global definitions with project custom roles.
// CUSTOM mutations validate the distinct project action vocabulary and available
// environments. Direct user/group assignments require existing identities and
// roles; removing a role cleans assignments in the same project transaction.
// AssignedRoles and NamedRoles separately resolve current membership-based and
// explicitly selected definitions. These lookups do not themselves grant access.
//
// Creation allocates project settings and its server-owned build-info repository
// together. DeleteProject refuses a project that repositories belong to
// (HoldsRepositoriesError). Otherwise deletion removes administration and releases
// the two repositories the server keeps for the project, <key>-build-info and
// <key>-release-bundles-v2, retaining their contents.
// RemoveProject, for a project that its source instance deleted, refuses nothing and
// releases every repository, and UnassignMissingProjects does so at start-up for
// repositories whose project is already gone. Environment rename updates role, assignment and
// repository references atomically; deletion refuses references still in use.
// InUseError and LimitError carry what refused a change, which the stage
// operations (core/stages) word differently.
// InLifecycleError refuses to rename or delete an environment a lifecycle
// promotes through.
// access/adapters/http binds administration with explicit wire conversions.
// Every compound operation takes the project snapshot guard before its records,
// and no transaction spans network I/O or streaming.
//
// StorageAccounting surrounds the application composition's root transactions.
// Actual item, retained raw-cache, transformed-copy and ownership deltas settle
// together before event acknowledgment and lease fences. Lazy initialization
// uses canonical scalar totals before mutation. The durable warning handoff
// shares that transaction. WarningDelivery resolves current enabled project
// administrators and mail configuration, then submits SMTP outside metadata
// transactions. Its pre-DATA snapshot checks the current lifetime, occurrence,
// recipients, configuration and lease generation again. Missing or disabled
// mail transport follows the queue's existing retry/parking policy; an obsolete
// warning or one with no deliverable current administrators is suppressed.
// Message-ID and Date derive from the durable occurrence and enqueue time;
// acknowledgement loss can resend that identity. An omitted sender uses the
// local artifactweave@localhost fallback, an implementation choice rather than
// an observed vendor address. Message wording is likewise a local choice and
// reports immutable transition facts, not a new public storage-usage endpoint.
// Quota and email-policy edits settle a zero byte delta, so enabling/disabling
// notifications or changing the threshold does not wait for another upload.
//
// StorageAccounting's optional Admission hook receives the whole root
// transaction's net content delta, across projects, unassigned repositories
// and rows of no repository, before any project counter settles: the global
// storage quota (quotaConfig), checked first as 7.x's assertStorageQuota
// does. Its refusal fails the transaction, so neither quota exempts the
// other and a refused write leaves no counters, items or warnings
// (https://github.com/weaveplatform/artifactweave/issues/1830).
//
// BindRepository, RemoveRepository and RepositoryShare (binding.go) are the
// access part of the artifacts module's repository lifecycle, each in the
// caller's transaction: the binding published under the project guard, a
// deleted repository's key removed from permission targets
// (permission.ForgetRepository) with its binding, and one repository's share
// with one project with its sharing revision. ShareOf decides whether an
// assignment shares with a project and from when.
//
// # References
//
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Full package
//     tree", and "Access and identity".
//   - Plan:
//     docs/implementation/plan.md#p11-projects-webhooks-retention-replication.
//   - Context map: the access row, restated in the module root's doc.go;
//     https://github.com/weaveplatform/artifactweave/issues/958 holds the
//     map.
//   - Decision 0013:
//     docs/research/decisions/0013-projects-and-environments.md.
//   - docs/research/project-roles-membership-contract-audit.md.
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md,
//     "Placeholders".
//
// # Status
//
// P11 PRJ-01 supplies administration over the role and identity foundations.
// PRJ-02 activates current role-derived content and management grants, with
// guarded role-token mint/use and project lifetime boundaries. Repository
// attachment and standard sharing publish canonical configuration and Access
// assignments in one guarded transaction (PRJ-03). Quotas retain their separate
// P11 owner.
// The contract audit's unresolved vendor validation/scope edges remain qualified.
// The repository binding, removal and share rules (binding.go) moved here from
// the module root (DRIFT-03f).
package project
