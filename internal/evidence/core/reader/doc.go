// Package reader reads evidence for a caller: the store's records, less
// those whose subject the caller may not read.
//
// # Role
//
// evidence module, core layer. Reader implements evidence/api's Reader,
// which the module publishes for the REST reads and the OneModel gateway of
// later tickets. It imports artifacts and access only through their api
// packages.
//
// # Inputs
//
//   - The caller's context, which must carry a permission decider.
//   - An id, or an evidenceapi.Query with a kernel.Page.
//   - Reader's parts: the module's store, the artifacts module's repository
//     lookup, which gives a subject's repository its class, and the
//     module's authority.
//
// # Outputs
//
//   - ByID, Search and Count, as evidence/api's Reader describes them.
//
// # Invariants
//
//   - A context without a decider is refused with kernel.ErrForbidden
//     before anything is read.
//   - A record is shown only when the caller holds Read on the subject's
//     path in the subject's repository, in the build section for a build's
//     document. A record whose repository no longer exists is shown to no
//     one, an administrator included.
//   - ByID answers a missing record, a revoked one that was not asked for
//     and an unreadable one with the same error and text.
//   - Search passes over unreadable records without counting them, so a
//     page is short only at the end of the list, and returns a cursor only
//     when a readable record follows. Count counts readable records only.
//   - A failure to read the store or a repository is an error, never an
//     empty answer.
//
// # References
//
//   - Research 46: docs/research/46-evidence.md, "Permissions".
//   - Decision 0006: docs/research/decisions/0006-permissions.md.
//   - Decision 0043: docs/research/decisions/0043-api-reliability.md (lists
//     page by key).
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Adding a new
//     business domain: Evidence (P23)".
//   - https://github.com/weaveplatform/artifactweave/issues/2762
//
// # Status
//
// Implemented P23: Reader (FND-02, #2762). EVD-04 (#2772) adds the further
// filters, the order, the cursors and Documents.
//
// # Testing
//
//   - reader_test.go: TestUnitReaderShowsOnlyReadableEvidence (pages across
//     unreadable records, the build section, a deleted repository, one text
//     for hidden and missing) and TestUnitReaderRefusesAndReportsFailures.
//   - test/server/evidence: TestAccEvidenceReaderFilters, with the real
//     access and artifacts modules on both databases.
package reader
