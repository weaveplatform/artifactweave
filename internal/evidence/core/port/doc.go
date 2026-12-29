// Package port declares the evidence module's ports: the evidence store and
// Store, the part of the metadata store the module uses.
//
// # Role
//
// evidence module, core layer, store ports. The module's adapters implement
// EvidenceStore and Store: adapters/sql over the shared SQL unit of work and
// adapters/inmem over a shared memtx.Store, both held to the contract in
// adapters/storetest. The ports take and return the module's published
// types (evidence/api) and kernel.Page, and join the unit of work of
// platform/tx.
//
// # Inputs
//
//   - Records to store, ids to look up, revoke, reactivate and delete, and an
//     evidenceapi.Query with a kernel.Page to list.
//   - The context of the caller's transaction, which every store call joins.
//
// # Outputs
//
//   - EvidenceStore: Create, ByID, Search, Revoke, Reactivate and Delete.
//   - Store: tx.Runner, EvidenceRecords and Events, the platform's module
//     event stream.
//   - Cursor, After, Position and Compare: the list's orders and cursors,
//     written and read in one place for both adapters and for the reader,
//     which ends a page at a record of its own choosing and gives every
//     record it returns a cursor.
//   - SubjectFolder and SubjectFile: the two parts of a subject's path a
//     search filters by, which the SQL adapter stores in columns of their
//     own.
//
// # Invariants
//
//   - Errors are the kernel's sentinels, wrapped: kernel.ErrConflict for a
//     stored id, kernel.ErrNotFound for an unknown one, kernel.ErrInvalid
//     for a revocation at the zero time, kernel.ErrInvalidCursor for a
//     cursor that is not the list's.
//   - ByID returns revoked records too; the caller decides whether to show
//     one.
//   - Revoking a revoked record keeps the first time and name.
//   - Reactivate clears a revocation and replaces the verdict in one
//     step, and touches nothing else of the record. A record that is not
//     revoked is kernel.ErrConflict and keeps its verdict: only an upload
//     that found the record revoked may judge it again.
//   - The list is in the query's order: by its field in its direction and
//     then by id, ascending, text byte by byte on every engine. The zero
//     order is newest first.
//   - A cursor names its order. One of another order, or of another list,
//     is kernel.ErrInvalidCursor; an order that names no field is
//     kernel.ErrInvalid.
//   - A search's verified filter and order are Verdict.Verified, whatever
//     terms the adapter decides it in.
//   - The store checks no permission and reads no verdict as trust.
//
// # References
//
//   - Research 46: docs/research/46-evidence.md.
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md
//     (core declares the ports its adapters implement).
//   - Decision 0043: docs/research/decisions/0043-api-reliability.md (lists
//     page by key).
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Adding a new
//     business domain: Evidence (P23)".
//   - https://github.com/weaveplatform/artifactweave/issues/2762
//
// # Status
//
// Implemented P23: Store, EvidenceStore, Cursor and After (FND-02, #2762);
// the orders, a cursor of any record, and the folder and file name of a
// subject (EVD-04, #2772); Reactivate (EVD-05, #2773).
//
// # Testing
//
// store_test.go: TestUnitCursorsBelongToTheirOrder,
// TestUnitCompareAndBeyondAgree and TestUnitSubjectFolderAndFile. adapters/
// storetest holds every implementation to the contract, refused cursors
// included, and core/reader's tests page with Cursor.
package port
