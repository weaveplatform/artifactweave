// Package inmem is the in-memory implementation of the evidence module's
// stores: evidence records with their verdicts and attachments.
//
// # Role
//
// evidence module, adapter layer (in-memory): the reference implementation
// of the module's port.Store over a shared memtx.Store. The composite
// in-memory store in app/adapters/inmem builds one Store over its own
// memtx.Store and delegates EvidenceRecords to it. The package imports the
// standard library, the kernel, the platform and the module's api and core
// only.
//
// # Inputs
//
//   - New: the *memtx.Store whose tables hold the rows.
//   - The port's calls, with the context of the caller's transaction, if
//     there is one.
//
// # Outputs
//
//   - Store, from New, with EvidenceRecords and Events, and memtx's Tx,
//     AfterCommit and Close.
//
// # Invariants
//
//   - The rows live in the table evidence_records of the shared memtx.Store,
//     one row holding a record with its verdict and attachments, so every
//     call joins the transaction that the caller's context carries,
//     whichever module's store began it.
//   - The list's orders and cursors are the SQL store's: the query's
//     field in its direction, by default the creation time descending,
//     then id ascending, continued by port.Cursor. The filters are the
//     SQL store's too, verified by Verdict.Verified itself.
//   - A record without attachments reads back with none, nil, as the SQL
//     store reads it.
//
// # References
//
//   - Research 46: docs/research/46-evidence.md.
//   - Decision 0015: docs/research/decisions/0015-testing-and-acceptance.md
//     (the in-memory store is the contract's reference backend).
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md
//     ("Persistence": one in-memory database for every module store).
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Adding a new
//     business domain: Evidence (P23)".
//   - https://github.com/weaveplatform/artifactweave/issues/2762
//
// # Status
//
// Implemented P23: Store, New and the record store (FND-02, #2762); the
// search's further filters and orders (EVD-04, #2772); Reactivate (EVD-05,
// #2773).
//
// # Testing
//
// inmem_test.go: TestUnitContract runs the evidence contract
// (adapters/storetest.Run). The metadata store's contract (app/storetest)
// runs the same cases on the composite in-memory store.
package inmem
