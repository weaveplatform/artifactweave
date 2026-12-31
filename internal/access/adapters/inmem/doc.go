// Package inmem is the in-memory implementation of the access module's
// stores: users, groups and their memberships, permissions, tokens, key
// pairs, certificates, trusted, token signing and bundle signing keys,
// projects with their roles, environments, members and repository
// assignments, and API restrictions.
//
// # Role
//
// access module, adapter layer (in-memory): the reference implementation of
// the module's port.Store over a shared memtx.Store. The composite
// in-memory store in app/adapters/inmem builds one Store over its own
// memtx.Store and delegates Users, Groups, Permissions, Tokens, Keys,
// Projects and APIRestrictions to it. The package imports the standard
// library, the kernel, the platform and the module's core and api only.
//
// # Inputs
//
//   - New: the *memtx.Store whose tables hold the rows.
//   - The port's calls, with the context of the caller's transaction, if
//     there is one.
//
// # Outputs
//
//   - Store, from New, with Users, Groups, Permissions, Tokens, Keys,
//     Projects, APIRestrictions, Origins, ExternalMemberships,
//     ExternalSubjects and MFA, and memtx's Tx, AfterCommit and Close. Writes
//     that remove a membership or a user drop its external and MFA records, as the SQL
//     schema's cascades do (pruneExternal).
//     Permissions' Page answers as the SQL store's does, gathering and
//     sorting the matches first because the table is a map (#1408).
//
// # Invariants
//
//   - The rows live in tables of the shared memtx.Store under the SQL
//     tables' names (users, user_groups, group_members, permissions, tokens,
//     keypairs, certificates, trusted_keys, signing_keys,
//     bundle_signing_keys, projects, roles,
//     environments, project_members, project_repositories, api_restrictions,
//     api_restriction_audit, external_memberships, external_subjects,
//     user_mfa and lifecycles, which holds its stages too), so every call
//     joins the transaction that the caller's context carries, whichever
//     module's store began it. A
//     permission holds its grants and targets, and an assignment the
//     projects it is shared with, which the SQL store keeps in tables of
//     their own.
//   - Secrets are kept as given: nothing here outlives the process, so
//     there is nothing to seal.
//   - A name filter folds case when it reads, with strings.ToLower, as the
//     SQL store's search names are folded when they are written.
//
// # References
//
//   - Decision 0005: docs/research/decisions/0005-authentication-and-tokens.md.
//   - Decision 0006: docs/research/decisions/0006-authorization-native-permission-model.md.
//   - Decision 0013: docs/research/decisions/0013-projects-and-environments.md.
//   - Decision 0015: docs/research/decisions/0015-testing-and-acceptance.md
//     (the in-memory store is the contract's reference backend).
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md
//     ("Persistence": one in-memory database for every module store;
//     "Names the migration introduces", which lists Store and New).
//   - Target layout: docs/research/architecture-options/5-modular-monolith.md,
//     "Full package tree" (the access adapters) and "Package mapping" (the
//     metadata store's in-memory store split per owner).
//   - Plan: docs/implementation/plan.md#p2-stores,
//     #p4-identity-and-authorization,
//     #p11-projects-webhooks-retention-replication and
//     #p9d-modular-monolith-migration, epic STO
//     (https://github.com/weaveplatform/artifactweave/issues/939).
//   - https://github.com/weaveplatform/artifactweave/issues/1060
//
// # Status
//
// Implemented P2: the user, group, permission, token, key and project
// stores, as the metadata store's (pull request 3). The identity listings
// and the API restriction store came with retry safety and bounded API
// execution (pull request 905). Moved here in P9d, which added Store and New.
// P14 AFED-01 (#2003) adds the origin store and reports every federable
// write (port.IdentityChanged); deleting an entity drops its origin.
// Identity writes outside a transaction open one when the store runs
// inside a composite, so the composite's publisher hears them. P15 KEY-02
// (#2085) adds the bundle signing key store (identity_bundle_keys.go).
// P22 LIFE-01a (#2689): a user row is the whole model.User, so the
// first-sign-in mark (SignInPending) is kept with no change here; the
// contract's user case covers it. P22 LIFE-01b (#2690) adds the external
// membership store's Release. P22 LIFE-03a (#2692): the user store's
// Update and Delete report a status change and a deletion
// (port.UserStatusChanged, port.UserDeleted), as the SQL store's do. P22
// LIFE-03b (#2693): the group and user writes report group and membership
// changes (port.GroupWritten, port.MembersChanged) as the SQL store's do,
// in the same order.
// P24 STG-02 (#2837) adds the lifecycles (lifecycles.go).
//
// # Testing
//
// inmem_test.go: TestUnitContract runs the access contract
// (adapters/storetest.Run) on stores from New over memtx.New(). The
// metadata store's in-memory store runs the same cases.
package inmem
