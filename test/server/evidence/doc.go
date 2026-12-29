// Package evidence qualifies the Evidence service's routes through the
// assembled application router, and the evidence module's permission
// checks and reader over the real access module.
//
// The suites of the create and the read by subject (subject_test.go) send
// every request through that router, over a blob store, with users whose
// permissions differ, trusted keys uploaded through the trusted key API and
// envelopes signed in the test.
//
// # Role
//
// Server-assembly tests owned by shared CI in test_ownership.json.
//
// # Inputs
//
// The production router from test/server/support/harness over isolated
// in-memory, SQLite memory/file and PostgreSQL metadata stores, with the
// seeded administrator, one user without permissions, and anonymous access
// switched on and off. For the create and the read by subject: local,
// federated, remote and virtual repositories, a published build, and
// stores that overwrite a subject during a create or fail the record's
// write.
//
// # Outputs
//
// Assertions for the two served reads (the service version and the
// configuration at both of its spellings), the error document every
// refusal below /evidence/ carries, and the request bodies the 501 stubs
// leave unread. For the create and the read by subject: the stored record,
// file and properties, each verdict, each refusal and what it leaves
// behind, and the one transaction the three writes share. For the module: a write judged by the caller's authority
// inside its transaction, and the reader's pages, counts and by-id reads
// for callers with different permissions.
//
// # References
//
//   - api/src/evidence/paths-evidence.yaml.
//   - docs/research/46-evidence.md.
//   - https://github.com/weaveplatform/artifactweave/issues/2761.
//   - https://github.com/weaveplatform/artifactweave/issues/2762.
//   - https://github.com/weaveplatform/artifactweave/issues/2767.
//
// # Status
//
// P23 FND-01: the version and configuration reads are served; the
// documented operations answer 501 until their own tickets. P23 FND-02:
// the module's authority and reader. P23 EVD-01: the create for a file and
// the read by subject.
//
// # Testing
//
// TestAccEvidenceConfig, TestAccEvidenceErrorShape,
// TestAccEvidenceStubsIgnoreRequestBody, TestAccEvidenceAuthorityIsCurrent
// and TestAccEvidenceReaderFilters each run over the in-memory store
// and, through sqltest.RunModule with owned scratch schemas, SQLite and
// PostgreSQL. So do subject_test.go's: TestAccEvidenceCreateAndReadBySubject,
// TestAccEvidenceStoresUnverifiedWithReason,
// TestAccEvidenceRefusesBadStatement, TestAccEvidenceBodyLimit,
// TestAccEvidenceSubjectRights, TestAccEvidenceAttachmentIsCopied,
// TestAccEvidenceDuplicateRace, TestAccEvidenceSubjectChangedDuringCreate,
// TestAccEvidenceFileCarriesFacts, TestAccEvidenceRepositoryClasses and
// TestAccEvidenceRecordAndFileCommitTogether.
package evidence
