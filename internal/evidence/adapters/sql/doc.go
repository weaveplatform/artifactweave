// Package sql is the SQL implementation of the evidence module's stores:
// evidence records with their verdicts and attachments, with the module's
// registration with the SQL layer.
//
// # Role
//
// evidence module, adapter layer (SQL). Store implements the module's
// port.Store (port.EvidenceStore over the shared unit of work, and the
// platform's module event stream) over a shared dialect.Store, on SQLite and
// PostgreSQL alike. Module registers the evidence stream
// (adapters/sql/migrations), last in the canonical module order. The
// composite SQL store in app/adapters/sql builds one Store over its own
// dialect store, delegates EvidenceRecords to it and names Module in its
// module list. Like every module SQL adapter it is named sql after its
// directory, so an importer that also needs database/sql names one of the
// two.
//
// # Inputs
//
//   - New: a *dialect.Store over a database that holds the evidence stream's
//     tables, and the platform stream's for Events.
//   - The port's calls, with the context of the caller's transaction, if
//     there is one.
//
// # Outputs
//
//   - Store, from New, with EvidenceRecords and Events, and the dialect
//     store's Tx, AfterCommit and Close.
//   - Module: the name evidence and the stream migrations.FS. It seals no
//     column.
//
// # Invariants
//
//   - Store is built over the shared *dialect.Store, so every call joins
//     the unit of work that the caller's context carries, whichever
//     module's store began it (decision 0044, "Persistence").
//   - A record, its verdict and its attachments are written in one
//     transaction and read together: a record without a verdict does not
//     exist. Deleting a record deletes both with it (ON DELETE CASCADE).
//   - Revoke is the only statement that updates a stored record, and it
//     touches evidence_records alone; nothing updates evidence_verdicts.
//   - The list is ordered by created_at descending and then id ascending,
//     and its cursor is port.Cursor's, the same in the in-memory store.
//   - The store checks no permission: core/authority and core/reader do.
//
// # References
//
//   - Research 46: docs/research/46-evidence.md.
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md
//     ("Persistence": one dialect.Module per module in the canonical order).
//   - Decision 0017: docs/research/decisions/0017-sealed-columns-and-master-key.md
//     (nothing here is sealed).
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Full package
//     tree", and "Adding a new business domain: Evidence (P23)".
//   - Plan: docs/implementation/plan.md#p23-evidence-and-provenance.
//   - https://github.com/weaveplatform/artifactweave/issues/2762
//
// # Status
//
// Implemented P23: Store, New, Module and the record store (FND-02, #2762).
//
// # Testing
//
//   - sql_test.go: TestAccContract runs the evidence contract
//     (adapters/storetest.Run) on SQLite in memory and in a file and on
//     PostgreSQL through sqltest.RunModule, and
//     TestAccStoreFailuresAreStoreErrors drops the stream's tables one by
//     one to show a refused statement is kernel.ErrStore and a create that
//     fails part of the way leaves no record.
//   - The metadata store's contract (app/storetest) runs the same cases on
//     the composite store.
package sql
