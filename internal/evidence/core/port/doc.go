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
//   - Records to store, ids to look up, revoke and delete, and an
//     evidenceapi.Query with a kernel.Page to list.
//   - The context of the caller's transaction, which every store call joins.
//
// # Outputs
//
//   - EvidenceStore: Create, ByID, Search, Revoke and Delete.
//   - Store: tx.Runner, EvidenceRecords and Events, the platform's module
//     event stream.
//   - Cursor and After: the list's cursor, written and read in one place for
//     both adapters and for the reader, which ends a page at a record of its
//     own choosing.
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
//   - The list is newest first and then by id, ascending.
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
// Implemented P23: Store, EvidenceStore, Cursor and After (FND-02, #2762).
//
// # Testing
//
// The ports have no behaviour of their own beyond the cursor: adapters/
// storetest holds every implementation to the contract, refused cursors
// included, and core/reader's tests page with Cursor.
package port
