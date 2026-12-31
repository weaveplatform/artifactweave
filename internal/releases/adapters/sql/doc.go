// Package sql is the SQL implementation of the releases module's stores:
// release bundles v1 with their artifacts, keeps, retention audits and
// exports, the distribution trackers with their per-peer jobs and the
// maintenance tokens, and release bundle v2 versions with their files,
// promotions and deleted versions, with the module's registration with the
// SQL layer.
//
// # Role
//
// releases module, adapter layer (SQL). Store implements the module's
// port.Store (port.BundleStore and port.DistributionStore over the shared
// unit of work) over a shared dialect.Store, on SQLite and PostgreSQL
// alike. Module registers the releases stream (adapters/sql/migrations),
// seventh in the canonical module order, with no sealed column. The
// composite SQL store in app/adapters/sql builds one Store over its own
// dialect store, delegates Bundles and Distribution to it and names
// Module in its module list. The package imports the standard library,
// the kernel, the platform, the module's core and its stream only.
//
// # Inputs
//
//   - New: a *dialect.Store over a database that holds the releases
//     stream's tables.
//   - The port's calls, with the context of the caller's transaction, if
//     there is one.
//
// # Outputs
//
//   - Store, from New, with Bundles, Distribution and Received, the four
//     release bundle v2 stores (lifecycle.go: Versions, VersionFiles,
//     Promotions and DeletedVersions), the platform store's Instance and Events over the same database (the
//     module event stream, DIST-08), and the dialect store's Tx,
//     AfterCommit and Close.
//   - Module: the name releases and the stream migrations.FS.
//
// # Invariants
//
//   - Store is built over the shared *dialect.Store, so every call joins
//     the unit of work that the caller's context carries, whichever
//     module's store began it (decision 0044, "Persistence").
//   - The store seals no column, so Module registers none: the keys that
//     sign bundles are in the key pair store (decision 0023), which the
//     access module owns.
//   - Replacing a bundle's artifacts clears and rewrites them in one
//     transaction: a replace that fails leaves the list as it was.
//   - The release bundle v2 tables keep a time as Unix milliseconds, 0
//     for none, so an order by one places a version never promoted alike on
//     both dialects. Adding files to a version or a promotion, and replacing
//     a version's, run in one transaction: a conflict adds nothing. A
//     version's files, promotions and promoted files go with its row through
//     the tables' cascades; a deleted version's snapshot has no foreign key.
//     Each order of a list is a fixed ORDER BY text chosen by name, never
//     the caller's text.
//   - The SQL text, the table names and the error texts are those the
//     metadata store's SQL store used before the module owned them.
//
// # References
//
//   - Decision 0023: docs/research/decisions/0023-release-bundles-and-distribution.md.
//   - Decision 0046: docs/research/decisions/0046-release-bundles-v2-and-lifecycle.md.
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md
//     ("Persistence": one dialect.Module per module in the canonical order;
//     "Names the migration introduces", which lists Store, New and Module).
//   - Target layout: docs/research/architecture-options/5-modular-monolith.md,
//     "Full package tree" (the releases adapters), "Storage and persistence"
//     (the releases SQL adapter) and "Storage and persistence" (RunModule).
//   - Plan: docs/implementation/plan.md#p2-stores,
//     #p15-release-bundles-v1-and-distribution and
//     #p9d-modular-monolith-migration, epic STO
//     (https://github.com/weaveplatform/artifactweave/issues/939).
//   - https://github.com/weaveplatform/artifactweave/issues/1059
//
// # Status
//
// Implemented P2: the bundle and distribution stores, as the metadata
// store's (pull request 3). Moved here in P9d, which added Store, New and
// Module. P15: migration 0002 adds a version's manifest digest and JWS,
// distributor, archive flag and source instance, and a (name, created_at)
// index for the newest-first lists (RB-03). Migration 0005 adds the
// retention singleton, the audit's order_by indexes and, on PostgreSQL,
// bytewise collation of the audit's sort columns; Candidates ranks versions
// per bundle name with ROW_NUMBER (RET-01). Migration 0003, reserved for
// DIST-03 (#2095) and landed after 0005, adds the receive store's staging
// and receipt tables (receive.go). Migration 0004, reserved for DIST-05
// (#2099) and landed after 0005, adds a tracker's friendly id, base
// priority and finish time and a job's site name, stream, counters, file
// errors and files in progress, renames the job's error to general_error,
// and indexes jobs by stream; trackers list newest first by created_at.
// P24: migration 0009 adds the five release bundle v2 tables and
// lifecycle.go their stores (FND-02, #2834).
//
// # Testing
//
//   - sql_test.go: TestAccContract runs the releases contract
//     (adapters/storetest.Run) on SQLite in memory and in a file through
//     sqltest.RunModule. The metadata store's contract runs the same cases
//     on PostgreSQL.
//     Its Lifecycle subtests are the release bundle v2 stores' contract.
//   - bundles_test.go: TestAccReleasesClosedDatabase (every call fails on a
//     closed pool), TestAccReleasesCorruptRows (a corrupt document, time or
//     size fails to read) and TestAccReleasesFailingStatements (a keep,
//     export, tracker, job or artifact replace fails when its statement
//     does, and the failed replace leaves the artifacts as they were).
//   - receive_test.go: TestAccReceiveClosedDatabase,
//     TestAccReceiveCorruptRows and TestAccReceiveFailingStatements, the
//     same for the receive store.
//   - lifecycle_test.go: TestAccLifecycleClosedDatabase,
//     TestAccLifecycleCorruptRows and TestAccLifecycleFailingStatements,
//     the same for the release bundle v2 stores.
//
// P18 serializes bundle-name mutations for the first-source calculation.
// PostgreSQL holds a transaction advisory lock even before a row exists.
// SQLite uses its existing immediate write transaction.
package sql
