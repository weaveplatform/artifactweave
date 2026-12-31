// Package port declares the access module's store ports: users, groups,
// permissions, tokens, keys, projects and API restrictions, the values
// their listings take and return, and Store, every store the module owns.
//
// # Role
//
// access module, core layer, store ports. The module's adapters implement
// them: adapters/sql, which seals the secret columns, and adapters/inmem.
// The metadata store's SQL and in-memory stores delegate their user, group,
// permission, token, key, project and API restriction accessors to those
// adapters, so both satisfy Store. The ports take and return the module's
// core/model values, its api's key pairs, certificates and resource types,
// and kernel.Page.
//
// # Inputs
//
//   - Users, groups and their memberships, permissions, token records, key
//     pairs, certificates, trusted and signing keys, projects with their
//     roles, environments, members and repository assignments, and API
//     restrictions, to store; names, ids, digests and keys to look up.
//   - An IdentityFilter, UserFilter or TokenFilter with a kernel.Page to
//     narrow a listing.
//   - The context of the caller's transaction, which every call joins.
//
// # Outputs
//
//   - UserStore, GroupStore and PermissionStore; TokenStore with DigestKind
//     and its Digest* constants; KeyStore; ProjectStore; and
//     APIRestrictionStore; ExternalMembershipStore and ExternalSubjectStore,
//     the provider-added memberships and stable subjects of external
//     sign-ins (P21, research 44). ExternalMembershipStore.Release drops
//     every provider's record of one membership and keeps the membership,
//     for the members a SCIM write lists (P22 LIFE-01b, #2690; research
//     45, "Linking provisioned users").
//   - IdentityFilter, IdentityResource, UserFilter, UserSummary,
//     TokenFilter, and APIRestriction with Validate.
//   - Store: tx.Runner, Users, Groups, Permissions, Tokens, Keys, Projects
//     and APIRestrictions, Origins, ExternalMemberships and
//     ExternalSubjects.
//
// # Invariants
//
//   - Every store joins the caller's unit of work: a call made with a
//     context inside Tx is part of that transaction, and is rolled back
//     with it.
//   - Errors are the kernel's sentinels, wrapped: kernel.ErrConflict for a
//     name, id, digest or alias that exists, kernel.ErrNotFound for a
//     missing record or a named group, member or project that does not
//     exist, and kernel.ErrInvalid for an API restriction the stores cannot
//     hold.
//   - Secrets are given and returned in plain text, and sealed at rest
//     (decision 0017): key pairs' private keys and passphrases, signing
//     keys' private keys and passphrases, and a purposed token's secret.
//     Other tokens are never stored, only their digests.
//   - A user summary leaves out password hashes, credentials and
//     memberships, so a listing cannot leak them.
//   - API restriction changes append to an audit that outlives the user.
//   - An external membership record never outlives its membership, and an
//     external subject never outlives its user.
//
// # References
//
//   - Decision 0005: docs/research/decisions/0005-authentication-and-tokens.md.
//   - Decision 0006: docs/research/decisions/0006-authorization-native-permission-model.md
//     (permissions mirrored by principal and by target).
//   - Decision 0013: docs/research/decisions/0013-projects-and-environments.md.
//   - Decision 0017: docs/research/decisions/0017-sealed-columns-and-master-key.md.
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md
//     ("Persistence" and "Names the migration introduces", which lists
//     Store).
//   - Target layout: docs/research/architecture-options/5-modular-monolith.md,
//     "Full package tree" (the access module's core/port/store.go), "Full
//     package tree" (its sql, inmem and storetest adapters), "Storage and
//     persistence" (each module owns its store ports) and "Package mapping"
//     (the metadata store split into each module's core/port/store.go).
//   - Plan: docs/implementation/plan.md#p2-stores, task 1,
//     #p4-identity-and-authorization and #p9d-modular-monolith-migration,
//     epic STO (https://github.com/weaveplatform/artifactweave/issues/939).
//   - https://github.com/weaveplatform/artifactweave/issues/1054
//
// # Status
//
// Implemented P2: UserStore, GroupStore, PermissionStore, TokenStore,
// KeyStore and ProjectStore, with the metadata store's in-memory, SQLite
// and PostgreSQL stores (pull request 3). The identity listings and
// APIRestrictionStore came with retry safety and bounded API execution
// (pull request 905). Moved here in P9d, where Store is declared. P14
// AFED-01 (#2003) adds identity_changes.go: the change reports every
// federable write makes (IdentityChanged, with IdentityChanges and
// QuietIdentityChanges) and OriginStore, reached through Store.Origins.
// P15 KEY-02 (#2085) adds BundleKeyStore, reached through Store.BundleKeys,
// and removes KeyStore.DefaultSigningKey, which nothing called: token
// signing keys have no default flag.
//
// P37 CLONE-01 (#2395): TokenFilter.Subjects selects the tokens of any of
// several subjects, for a clone's owner checks.
//
// P22 LIFE-03a (#2692) adds lifecycle_changes.go: what the user stores
// report to the lifecycle stager (UserStatusChanged, UserDeleted, with
// LifecycleChanges, which nets one root transaction, and WithAppliedFrom,
// which marks an applied write; QuietIdentityChanges does not silence
// them), and DeleteUserTokens, the deletion of a user's tokens that the
// identity service and the applier of another instance's changes share
// (research 45, "Events and federation"). P22 LIFE-03b (#2693) adds to it
// the group reports GroupWritten and MembersChanged, netted per group by
// LifecycleChanges.Groups, and QuietLifecycleChanges, which only the seed
// of a new installation uses.
// P24 STG-02 (#2837) adds a project's lifecycle to ProjectStore.
//
// # Testing
//
// The package declares only ports, so it has no tests of its own. The
// module's contract (adapters/storetest), with its Users, UserLockout,
// Groups, Memberships, Permissions, IdentityPages, Tokens, Keypairs,
// Certificates, TrustedKeys, SigningKeys, BundleSigningKeys,
// BundleKeysApartFromTokenKeys, Projects, Roles, Environments,
// Lifecycles, ProjectMembers, Assignments, APIRestrictions and
// APIRestrictionConcurrentAudit subtests, runs the ports on the module's
// in-memory and SQL adapters and on the metadata store's in-memory, SQLite
// and PostgreSQL stores. Each factory returns a Store, so the tests compile
// only while every one of those stores satisfies it.
package port
