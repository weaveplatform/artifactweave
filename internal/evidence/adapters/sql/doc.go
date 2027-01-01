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
//   - Revoke and Reactivate are the only statements that update a stored
//     record. Revoke touches evidence_records alone. Reactivate clears the
//     revocation and replaces the row of evidence_verdicts in one
//     transaction, so a record is never active under the verdict of an
//     earlier upload.
//   - The list is in the query's order, by default created_at descending,
//     and then id ascending, and its cursor is port.Cursor's, the same in
//     the in-memory store. Text is ordered and compared COLLATE "C" on
//     PostgreSQL, so both engines order it byte by byte.
//   - subject_folder and subject_file are the two parts of subject_path,
//     written with the record by port.SubjectFolder and port.SubjectFile
//     and, for records stored before the columns existed, by migration
//     0002 with the same result. Nothing else writes them.
//   - verified is not stored: a search filters and orders by one SQL
//     expression over the verdict's columns, held to Verdict.Verified by
//     the contract for every combination of them.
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
//   - https://github.com/weaveplatform/artifactweave/issues/2772
//
// # Status
//
// Implemented P23: Store, New, Module and the record store (FND-02, #2762);
// the search's further filters and orders, and migration 0002 (EVD-04,
// #2772); Reactivate (EVD-05, #2773); migration 0003, the column generated
// (P24 PRO-03, #2847).
//
// # Testing
//
//   - sql_test.go: TestAccContract runs the evidence contract
//     (adapters/storetest.Run) on SQLite in memory and in a file and on
//     PostgreSQL through sqltest.RunModule, and
//     TestAccStoreFailuresAreStoreErrors drops the stream's tables one by
//     one to show a refused statement is kernel.ErrStore and a create that
//     fails part of the way leaves no record, and a reactivation that
//     cannot write the verdict leaves the record revoked.
//     TestAccSearchMigrationFillsStoredRecords stores records under the
//     baseline, applies migration 0002 and finds them by folder and by
//     file name beside records stored after it.
//   - The metadata store's contract (app/storetest) runs the same cases on
//     the composite store.
package sql
