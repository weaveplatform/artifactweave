// Package sql is the SQL implementation of the access module's stores:
// users, groups and their memberships, permissions, tokens, key pairs,
// certificates, trusted, token signing and bundle signing keys, projects
// with their roles, environments, members and repository assignments, and
// API restrictions, with the module's registration with the SQL layer.
//
// # Role
//
// access module, adapter layer (SQL). Store implements the module's
// port.Store (port.UserStore, port.GroupStore, port.PermissionStore,
// port.TokenStore, port.KeyStore, port.ProjectStore and
// port.APIRestrictionStore over the shared unit of work) over a shared
// dialect.Store, on SQLite and PostgreSQL alike. Module registers the access
// stream (adapters/sql/migrations), its nine sealed columns and the
// identity-search backfill, third in the canonical module order. The
// composite SQL store in app/adapters/sql builds one Store over its own
// dialect store, delegates Users, Groups, Permissions, Tokens, Keys,
// Projects and APIRestrictions to it and names Module in its module list.
// The package imports the standard library, the kernel, the platform, the
// module's core and api and its stream only.
//
// # Inputs
//
//   - New: a *dialect.Store over a database that holds the access stream's
//     tables, with the keyring that seals its secret columns, or none.
//   - The port's calls, with the context of the caller's transaction, if
//     there is one.
//
// # Outputs
//
//   - Store, from New, with Users, Groups, Permissions, Tokens, Keys,
//     Projects, APIRestrictions, Origins, ExternalMemberships,
//     ExternalSubjects and MFA, and the dialect store's Tx, AfterCommit and Close. Permissions' Page seeks on the permission name and reads
//     one row past the page, keeping with a grant filter only the
//     permissions whose grants on permission_grants' principal index name
//     the filter's users or groups (#1408).
//   - Module: the name access, the stream migrations.FS, the nine sealed
//     columns and the AfterMigrate hook.
//
// # Invariants
//
//   - Store is built over the shared *dialect.Store, so every call joins
//     the unit of work that the caller's context carries, whichever
//     module's store began it (decision 0044, "Persistence"). That is what
//     lets deleting a key pair clear the repositories that name it, and
//     renaming an environment rename it in repository configurations, in
//     the transaction that changes the access rows.
//   - Every column the store seals is in Module: keypairs.private_key and
//     keypairs.passphrase under the key pair's name, signing_keys.private_key
//     and signing_keys.passphrase under the signing key's alias,
//     bundle_signing_keys.private_key and bundle_signing_keys.passphrase
//     under the bundle key's alias (a rename reseals both under the new
//     alias in the same transaction), certificates.private_key under the certificate's alias,
//     tokens.secret under the token's id and user_mfa.secret under the
//     user name, each with its table.column as the
//     purpose, so key rotation re-seals them (decision 0017). Neither the
//     purpose nor the row id ever changes: both are authenticated with every
//     value.
//   - AfterMigrate fills the lowercase search names that users and groups
//     lack, one bounded page per transaction, folding case in Go because the
//     engines fold it by their own rules (decision 0043). The metadata
//     store's open runs it after the artifacts module's repository header
//     backfill, and before the server serves.
//   - The SQL text, the table names, the purpose strings, the row ids and
//     the error texts are those the metadata store's SQL store used before
//     the module owned them.
//
// # References
//
//   - Decision 0005: docs/research/decisions/0005-authentication-and-tokens.md.
//   - Decision 0006: docs/research/decisions/0006-authorization-native-permission-model.md.
//   - Decision 0013: docs/research/decisions/0013-projects-and-environments.md.
//   - Decision 0017: docs/research/decisions/0017-sealed-columns-and-master-key.md.
//   - Decision 0043: docs/research/decisions/0043-api-reliability.md (the
//     identity listings and their search names).
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md
//     ("Persistence": one dialect.Module per module in the canonical order,
//     backfills as AfterMigrate hooks; "Names the migration introduces",
//     which lists Store, New and Module).
//   - Target layout: docs/research/architecture-options/5-modular-monolith.md,
//     "Full package tree" (the access adapters), "Storage and persistence"
//     (the access migrations) and "Storage and persistence" (RunModule).
//   - Plan: docs/implementation/plan.md#p2-stores,
//     #p4-identity-and-authorization,
//     #p11-projects-webhooks-retention-replication and
//     #p9d-modular-monolith-migration, epic STO
//     (https://github.com/weaveplatform/artifactweave/issues/939).
//   - https://github.com/weaveplatform/artifactweave/issues/1060
//   - https://github.com/weaveplatform/artifactweave/issues/1408 (lists
//     paged in the store).
//
// # Status
//
// Implemented P2: the user, group, permission, token, key and project
// stores, as the metadata store's (pull request 3). The identity listings
// and the API restriction store came with retry safety and bounded API
// execution (pull request 905). Moved here in P9d, which added Store, New and
// Module. Permissions' Page came with store paging of the Access v2
// permissions list (#1408). P14 AFED-01 (#2003) adds the identity_origins
// table (migration 0008) and its store, and reports every federable write
// (port.IdentityChanged); deleting an entity drops its origin. P15 KEY-02
// (#2085) adds the bundle_signing_keys table (migration 0009) and its
// store (identity_bundle_keys.go), and drops signing_keys.is_default.
// P17 HOOK-08 (#2263) adds tokens.expiry_notified_at (migration 0010),
// with ExpiringUnnotified and MarkExpiryNotified.
// P19a PSR-01 (#487) adds project_repositories.share_mode and
// shared_with_all_at and project_repository_shares.shared_at (migration
// 0011): the stored sharing mode and when each share was made.
// P21 ID-02 (#2629) adds external_memberships and external_subjects
// (migrations 0012 and 0013) and their stores (external.go); users and
// groups updates now write only the memberships that change, so a kept
// membership keeps the external_memberships row that cascades from it.
// P21 ID-04 (#2631) adds user_mfa (migration 0014) and its store
// (user_mfa.go), whose Advance is the TOTP replay guard.
// P22 LIFE-01a (#2689) adds users.sign_in_pending (migration 0015), false
// for every user stored before it (research 45, "First sign-in of a
// provisioned user"). P22 LIFE-01b (#2690) adds the external membership
// store's Release (external.go), one DELETE over external_memberships that
// leaves group_members alone. P22 LIFE-03a (#2692): users.Update reads the
// stored status before its UPDATE and reports a change of it, and
// users.Delete reports the deletion (port.UserStatusChanged,
// port.UserDeleted); a lock and an unlock report neither. P22 LIFE-03b
// (#2693): the group and user writes report what they did to groups and
// memberships (port.GroupWritten, port.MembersChanged). groups.Update reads
// the stored row first and reports an update only when a field differs,
// and every write reports only the member rows it inserted or deleted;
// users.Delete reads the user's groups before it deletes them.
//
// P37 CLONE-01 (#2395): PrepareClone deletes the token records whose origin is
// a peer, and TokenFilter.Subjects lists the tokens of any of several
// subjects.
// P24 STG-01 (#2836) adds an environment's category and times (migration
// 0016). P24 STG-02 (#2837) adds lifecycles and lifecycle_stages (migration
// 0017, lifecycles.go).
//
// # Testing
//
//   - clone_test.go: TestAccPrepareClone (peer tokens go, local ones stay)
//     on SQLite and PostgreSQL, and TestAccPrepareCloneFails.
//   - sql_test.go: TestAccContract runs the access contract
//     (adapters/storetest.Run) on SQLite in memory and in a file through
//     sqltest.RunModule. The metadata store's contract runs the same cases
//     on PostgreSQL.
//   - identity_test.go: TestAccIdentityFaults (a statement that fails
//     anywhere inside an identity call surfaces as an error, never as a
//     store sentinel) and TestAccSealedIdentityColumns (key material is
//     sealed at rest, and a store without the keyring cannot read it),
//     TestAccBundleKeyRenameReseals (a renamed bundle key reseals under its
//     new alias and still unseals) and TestAccBundleKeyOneDefault (the
//     partial unique index refuses a second default bundle key).
//   - identity_query_test.go: TestAccIdentityPagingAtScale (first and late
//     pages over 5000 users, and an index seek for the late page, on SQLite
//     and on PostgreSQL) and TestAccIdentitySearchUpgrade (AfterMigrate
//     fills missing search names, and a second run changes nothing) and
//     TestAccSignInPendingUpgrade (users stored before migration 0015 are
//     not pending, the column round-trips, and the migration rolls back,
//     on SQLite and on PostgreSQL).
//   - core_reads_test.go: TestAccCoreReadsBesideTheWriter (the services'
//     reads that no caller's transaction holds need no writer on SQLite and
//     return one state) and TestAccWarningDeliveryBesideTheWriter.
//   - stage_upgrade_test.go: TestAccStageCategoryUpgrade (environments
//     stored before migration 0016 are promote stages with unknown times,
//     and the migration rolls back, on SQLite and on PostgreSQL).
//   - list_pages_test.go: TestAccAccessListsAtScale (first and late pages
//     of the v2 permissions, every one and one user's, of the group names
//     and of the API restriction audit, each over 5000 rows, with their
//     timings and plans, on SQLite and on PostgreSQL; the unfiltered seeks
//     must read an index). permission_page_export_test.go hands it the
//     statement Permissions' Page sends.
//   - projects_test.go: TestAccProjectsFaults (a fault injected after a
//     successful statement fails the project call) and
//     TestAccProjectsUnmigrated (every project call reports the driver's
//     error on a database without the schema).
//   - trusted_keys_race_test.go: TestAccTrustedKeyEnsureRaceInsideTransaction
//     (an Ensure of an alias another transaction holds uncommitted, made
//     inside a transaction, answers the held key or a conflict and leaves
//     its transaction usable, on SQLite and on PostgreSQL, #2130).
package sql
