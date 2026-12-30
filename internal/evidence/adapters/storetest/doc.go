// Package storetest is the contract suite of the evidence module's stores:
// one set of expectations that every implementation of the evidence store
// must meet.
//
// # Role
//
// evidence module, adapter layer, test support. The module's SQL and
// in-memory adapters run Run with a Factory that returns a fresh store; the
// metadata store's contract runs it too, so its in-memory, SQLite and
// PostgreSQL stores pass the same cases. The package imports the standard
// library, the kernel, the platform and the module's api and core only.
//
// # Inputs
//
//   - Run: a Factory, which returns a fresh, empty port.Store and registers
//     its cleanup with t.
//
// # Outputs
//
//   - Factory and Run.
//   - The subtests, one per concern, each on a store of its own:
//     EvidenceRoundTrip (a record reads back with its verdict and its
//     attachments in order, and a stored id is kernel.ErrConflict),
//     EvidenceSearch (the order, each filter, pages of every size and
//     refused cursors), EvidenceSearchFilters (the folder, the file name,
//     the entity, the subject types, the document, the predicate, the
//     creator, the provider, the stage and both time bounds), EvidenceSearchOrders (every order
//     and direction byte by byte, a cursor from every record, a cursor of
//     another order), EvidenceSearchVerified (the filter and the order
//     against Verdict.Verified for every combination of the verdict's
//     columns), EvidenceRevoke (the first revocation is kept, the
//     verdict untouched), EvidenceReactivate (the revocation cleared and
//     the verdict replaced, an active record refused and unchanged, an
//     unknown id), EvidenceDelete (the verdict and attachments go
//     with the record) and EvidenceUnitOfWork (commit and rollback with the
//     caller's transaction, the event stream, a cancelled context).
//
// # Invariants
//
//   - Every expectation is built with storekit.Want, so a store that returns
//     local times or more than microseconds fails.
//
// # References
//
//   - Decision 0015: docs/research/decisions/0015-testing-and-acceptance.md
//     (one contract suite per store port).
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md
//     ("Persistence": contract suites).
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Adding a new
//     business domain: Evidence (P23)" and "Tests and enforcement".
//   - https://github.com/weaveplatform/artifactweave/issues/2762
//
// # Status
//
// Implemented P23: Factory and Run (FND-02, #2762); the filters, orders
// and verified cases (EVD-04, #2772); the reactivation (EVD-05, #2773).
//
// # Testing
//
// The suite is the test: adapters/sql runs it as TestAccContract,
// adapters/inmem as TestUnitContract, and app/storetest on both composite
// stores.
package storetest
