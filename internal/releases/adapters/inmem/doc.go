// Package inmem is the in-memory implementation of the releases module's
// stores: release bundles v1 with their artifacts, keeps, retention audits
// and exports, the distribution trackers with their per-peer jobs, and
// release bundle v2 versions with their files, promotions and deleted
// versions.
//
// # Role
//
// releases module, adapter layer (in-memory): the reference implementation
// of the module's port.Store over a shared memtx.Store. The composite
// in-memory store in app/adapters/inmem builds one Store over its own
// memtx.Store and delegates Bundles and Distribution to it. The package
// imports the standard library, the kernel, the platform and the module's
// core only.
//
// # Inputs
//
//   - New: the *memtx.Store whose tables hold the rows.
//   - The port's calls, with the context of the caller's transaction, if
//     there is one.
//
// # Outputs
//
//   - Store, from New, with Bundles, Distribution and Received, the four
//     release bundle v2 stores (lifecycle.go: Versions, VersionFiles,
//     Promotions and DeletedVersions), the platform store's Instance and Events over the same memtx.Store (the
//     module event stream, DIST-08), and memtx's Tx, AfterCommit and
//     Close.
//
// # Invariants
//
//   - The rows live in tables of the shared memtx.Store under the SQL
//     tables' names (release_bundles, bundle_artifacts, bundle_keeps,
//     bundle_audits, bundle_exports, bundle_retention_config,
//     distribution_trackers, distribution_jobs,
//     distribution_maintenance_tokens, bundle_staged_manifests,
//     bundle_staged_artifacts and bundle_receipts), so every call joins the
//     transaction that the
//     caller's context carries, whichever module's store began it.
//   - Deleting a bundle deletes its artifacts, keep and export in the same
//     call, as the SQL tables' cascades do; its retention audits stay.
//   - The release bundle v2 rows live under their SQL tables' names too
//     (release_bundle_v2_versions, release_bundle_v2_files,
//     release_bundle_v2_promotions, release_bundle_v2_promoted_files and
//     release_bundle_v2_deleted), with times to the millisecond. Deleting a
//     version deletes its files, promotions and promoted files, and
//     deleting a promotion its promoted files, as the cascades do. Each list
//     sorts as the SQL store's ORDER BY of the same name does, and a write
//     checks for a conflict before it changes a row.
//
// # References
//
//   - Decision 0023: docs/research/decisions/0023-release-bundles-and-distribution.md.
//   - Decision 0046: docs/research/decisions/0046-release-bundles-v2-and-lifecycle.md.
//   - Decision 0015: docs/research/decisions/0015-testing-and-acceptance.md
//     (the in-memory store is the contract's reference backend).
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md
//     ("Persistence": one in-memory database for every module store;
//     "Names the migration introduces", which lists Store and New).
//   - Target layout: docs/research/architecture-options/5-modular-monolith.md,
//     "Full package tree" (the releases adapters) and "Package mapping" (the
//     metadata store's in-memory store split per owner).
//   - Plan: docs/implementation/plan.md#p2-stores,
//     #p15-release-bundles-v1-and-distribution and
//     #p9d-modular-monolith-migration, epic STO
//     (https://github.com/weaveplatform/artifactweave/issues/939).
//   - https://github.com/weaveplatform/artifactweave/issues/1059
//
// # Status
//
// Implemented P2: the bundle and distribution stores, as the metadata
// store's (pull request 3). Moved here in P9d, which added Store and New. The
// services that call them arrive with P15; RB-03 added the newest-first
// offset List and Latest, DIST-03 (#2095) the receive store (receive.go),
// and DIST-05 (#2099) caller-drawn tracker ids, friendly ids and
// JobByStream.
// P24: the release bundle v2 stores (FND-02, #2834).
//
// # Testing
//
// inmem_test.go: TestUnitContract runs the releases contract
// (adapters/storetest.Run) on stores from New over memtx.New(). The
// metadata store's in-memory store runs the same cases.
// The existing transaction writer lock also serializes the P18
// first-source bundle count across concurrent version mutations.
package inmem
