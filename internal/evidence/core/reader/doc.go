// Package reader reads evidence for a caller: the store's records, less
// those whose subject the caller may not read and those about content the
// subject's path no longer holds.
//
// # Role
//
// evidence module, core layer. Reader implements evidence/api's Reader,
// which the module's REST reads use and the module publishes for the
// OneModel gateway of a later ticket. It imports artifacts and access only through their api
// packages.
//
// # Inputs
//
//   - The caller's context, which must carry a permission decider.
//   - An id, a list of ids, or an evidenceapi.Query with a kernel.Page.
//   - Reader's parts: the module's store; the artifacts module's repository
//     lookup, which gives a subject's repository its class; the module's
//     authority; Files, the artifacts module's evidence files, which tell
//     what each subject's path holds now and open the signed documents;
//     Packages, its package index, which names the version a file belongs
//     to; and Names (core/resolve), which finds the file a reserved entity
//     type and id stand for.
//
// # Outputs
//
//   - ByID, Search, Count, BySubjects and Documents, as evidence/api's
//     Reader describes them.
//
// # Invariants
//
//   - A context without a decider is refused with kernel.ErrForbidden
//     before anything is read.
//   - A record is shown only when the caller holds Read on the subject's
//     path in the subject's repository, in the build section for a build's
//     document. A record whose repository no longer exists is shown to no
//     one, an administrator included.
//   - A record is shown only while the file at its subject's path holds
//     the content the record is about (P23 ruling 62). That is read when
//     the record is, once a repository for each page of the store and only
//     for the records the caller may read, so an overwrite, a deletion and
//     the return of the earlier content each show at once. Without Files
//     no record is shown.
//   - ByID answers a missing record, a revoked one that was not asked for,
//     an unreadable one and one about overwritten content with the same
//     error and text. It alone fills the subject's name and version: a
//     build's from its document's path, another file's from the package
//     index when exactly one version holds it.
//   - Search passes over the records it does not show without counting
//     them, so a page is short only at the end of the list, and returns a
//     cursor only when a shown record follows. Each match carries the
//     cursor that continues after it. Count counts shown records only.
//   - Documents returns the document of each record ByID would show with
//     revoked evidence included, opens each file once, takes a bundle's
//     signatures from the envelope inside it, writes signatures in
//     standard base64 and leaves the predicate's bytes as uploaded. A
//     record whose file is gone has no document; a stored file that does
//     not parse is kernel.ErrStore.
//   - BySubjects reads the evidence of all its subjects as one list, never
//     one by one, and judges each record as Search does.
//   - A query by a reserved entity type (artifact, package-version,
//     build-version, release-bundle-version) selects the evidence of the
//     file its id names, however it was created, and without an id every
//     subject of that kind in the scope. An id that names no file selects nothing. A release bundle
//     version the caller may not read is evidenceapi.ErrSubjectNotFound,
//     whether or not it exists: the permission is asked and nothing is
//     looked up. Any other type is compared with the record.
//   - A failure to read the store, a repository, a subject's content or
//     the package index is an error, never an empty answer.
//
// # References
//
//   - Research 46: docs/research/46-evidence.md, "Permissions" and "REST
//     reads".
//   - Decision 0006: docs/research/decisions/0006-permissions.md.
//   - Decision 0043: docs/research/decisions/0043-api-reliability.md (lists
//     page by key).
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Adding a new
//     business domain: Evidence (P23)".
//   - https://github.com/weaveplatform/artifactweave/issues/2762
//   - https://github.com/weaveplatform/artifactweave/issues/2772
//   - https://github.com/weaveplatform/artifactweave/issues/2774
//
// # Status
//
// Implemented P23: Reader (FND-02, #2762); the current-content rule, a
// cursor for each match, the subject's name and version by id, and
// Documents (EVD-04, #2772); the reserved entity types (EVD-06, #2774).
// P24 PRO-03 (#2847): release bundle subjects, read by the right on the
// bundle and named by their version. GQL-01 (#2859): BySubjects, and the
// reserved type release-bundle-version.
//
// # Testing
//
//   - reader_test.go: TestUnitReaderShowsOnlyReadableEvidence (pages across
//     unreadable records, the build section, a deleted repository, one text
//     for hidden and missing), TestUnitReaderRefusesAndReportsFailures,
//     TestUnitReaderHidesEvidenceOfOverwrittenContent,
//     TestUnitReaderMatchesCarryTheirCursors,
//     TestUnitReaderNamesSubjectsReadByID,
//     TestUnitReaderResolvesReservedTypes, TestUnitReaderBySubjects,
//     TestUnitReaderBySubjectsRecords and
//     TestUnitReaderDocuments.
//   - test/server/evidence: TestAccEvidenceReaderFilters,
//     TestAccEvidenceSearchAfterOverwrite,
//     TestAccEvidenceSearchOrdersAndCursors, TestAccEvidenceByIDDocuments,
//     TestAccEvidenceByIDSubjectNames, TestAccEvidenceBySubjects and
//     TestAccEntityQuery, with the real access and artifacts modules on
//     both databases.
package reader
