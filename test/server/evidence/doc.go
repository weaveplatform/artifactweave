// Package evidence qualifies the Evidence service's routes through the
// assembled application router, and the evidence module's permission
// checks and reader over the real access module.
//
// The suites of the create and the read by subject (subject_test.go) send
// every request through that router, over a blob store, with users whose
// permissions differ, trusted keys uploaded through the trusted key API and
// envelopes signed in the test. So do the suites of the search and the
// read by id (search_test.go), which also ask the module's reader, built
// over the same store and blob store, for what REST does not offer: an
// order, a time bound, a count and the documents of many records. The
// suites of the revocation (revoke_test.go) and of the statement
// preparation (prepare_test.go) use the same world. The suites of the
// verdicts (verdicts_test.go) give the router a trust root and signer
// rules, as a server reads them at start, and post Sigstore bundles that
// attesttest's certificate authorities and transparency log signed. The
// suites of the evidence queries over GraphQL (onemodel_test.go) send the
// OneModel gateway, through the same router, the bodies jf sends. The
// suites of the entities (entity_test.go) add the repositories that hold
// their placeholders, which no request creates.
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
// write. For the revocation: a user who may revoke and not attach, a key
// that becomes trusted and is removed between uploads, and a store that
// fails a revocation before and after the record is written. For the
// preparation: a generic repository with one package version, a published
// build, and callers with rights on one of them alone. For the verdicts:
// a trust root the server is given and one it is not, signer rules by
// exact subject and by expression, a trusted EC key and a server key pair
// of the same name, and routers built again over one store with other
// rules, another root and none.
//
// # Outputs
//
// Assertions for the two served reads (the service version and the
// configuration at both of its spellings), the error document every
// refusal below /evidence/ carries. For the create and the read by subject: the stored record,
// file and properties, each verdict, each refusal and what it leaves
// behind, and the one transaction the three writes share. For the search
// and the read by id: each filter, the pages a caller's permissions leave,
// the one 404 of a record that is not shown, the subject's name and
// version, what an overwrite hides and the return of the content shows,
// every order with its cursors, and the predicate and signatures include
// adds. For the revocation: what every read shows before and after, the
// record, file, attachment and properties it leaves, the same 204 for a
// repeated and an empty one, each refusal, the verdict a reactivation
// decides, and the 503 that changes nothing. For the preparation: the
// statement for each kind of subject, signed and posted where the answer
// says and stored verified; the pre-authentication encoding; every refusal
// and that it stores nothing; and the same bytes for a subject the caller
// may not read as before it existed. For the verdicts: the result,
// reason, alias, rule and signer identity stored for each kind of upload,
// the verified each answers and reads with, and that neither a deleted
// key nor a restart with other trust changes a stored verdict.
// For the GraphQL queries: the fields jf asks for, the callers'
// different answers to one query, the null that hides evidence they may
// not read, revoked evidence with and without its flag, and pages in two
// orders.
// For the entities: the record and the placeholder a create stores for each
// scope, the reads that find it, what each refusal leaves behind, the
// evidence a reserved type shares with its file in both directions, and the
// reads by entity type over GraphQL and the reader.
// For the module: a write judged by the caller's authority inside
// its transaction, and the reader's pages, counts and by-id reads for
// callers with different permissions.
//
// # References
//
//   - api/src/evidence/paths-evidence.yaml.
//   - docs/research/46-evidence.md.
//   - https://github.com/weaveplatform/artifactweave/issues/2761.
//   - https://github.com/weaveplatform/artifactweave/issues/2762.
//   - https://github.com/weaveplatform/artifactweave/issues/2767.
//   - https://github.com/weaveplatform/artifactweave/issues/2772.
//   - https://github.com/weaveplatform/artifactweave/issues/2773.
//   - https://github.com/weaveplatform/artifactweave/issues/2771.
//   - https://github.com/weaveplatform/artifactweave/issues/2768.
//   - https://github.com/weaveplatform/artifactweave/issues/2774.
//   - https://github.com/weaveplatform/artifactweave/issues/2778.
//
// # Status
//
// P23 FND-01: the version and configuration reads. P23 FND-02:
// the module's authority and reader. P23 EVD-01: the create for a file and
// the read by subject. P23 EVD-04: the search and the read by id. P23
// EVD-05: the revocation and the reactivation. P23 EVD-03: the statement
// preparation for artifacts, packages and builds. P23 SIG-04: the verdict
// of a Sigstore bundle, by trust root and signer rule or by trusted key.
// P23 GQL-01: the evidence queries over GraphQL. P23 EVD-06: the entities.
// Evidence about release bundles is in test/server/releases, whose world
// has the releases module (P24 PRO-03, #2847).
//
// # Testing
//
// TestAccEvidenceConfig, TestAccEvidenceErrorShape,
// TestAccEvidenceAuthorityIsCurrent, TestAccEvidenceBySubjects
// and TestAccEvidenceReaderFilters each run over the in-memory store
// and, through sqltest.RunModule with owned scratch schemas, SQLite and
// PostgreSQL. So do subject_test.go's: TestAccEvidenceCreateAndReadBySubject,
// TestAccEvidenceStoresUnverifiedWithReason,
// TestAccEvidenceRefusesBadStatement, TestAccEvidenceBodyLimit,
// TestAccEvidenceSubjectRights, TestAccEvidenceAttachmentIsCopied,
// TestAccEvidenceDuplicateRace, TestAccEvidenceSubjectChangedDuringCreate,
// TestAccEvidenceFileCarriesFacts, TestAccEvidenceRepositoryClasses and
// TestAccEvidenceRecordAndFileCommitTogether; and search_test.go's:
// TestAccEvidenceSearchFilters, TestAccEvidenceSearchPagesByPermission,
// TestAccEvidenceByIDHidesTheReason, TestAccEvidenceByIDSubjectNames,
// TestAccEvidenceSearchAfterOverwrite,
// TestAccEvidenceSearchOrdersAndCursors, TestAccEvidenceByIDDocuments and
// TestAccEvidenceSearchInclude; and revoke_test.go's:
// TestAccRevokeHidesAndKeeps, TestAccRevokeIsRepeatable,
// TestAccRevokeRights, TestAccReactivateJudgesAgain and
// TestAccRevokeStoreFailure; and prepare_test.go's:
// TestAccPrepareSignAndPost, TestAccPreparePreAuthenticationEncoding,
// TestAccPrepareErrors, TestAccPrepareRefusesLaterPhases and
// TestAccPrepareHidesUnreadable; and verdicts_test.go's:
// TestAccEvidenceVerdicts, TestAccEvidenceKeySignedBundle and
// TestAccEvidenceVerdictIsFixed.
//
// lifecycle_test.go and lifecycle_formats_test.go (LIFE-01, #2780) add a
// world with the event bus and the module's consumer on it, driven by the
// test so that a read of the index follows every event, and a store that
// fails the writes a test arms: TestAccEvidenceLifecycleCopyAndMove,
// TestAccEvidenceLifecycleHiddenOnTransfer,
// TestAccEvidenceLifecycleOverwrite, TestAccEvidenceLifecycleTrashRestore,
// TestAccEvidenceLifecyclePurge, TestAccEvidenceLifecycleBatches,
// TestAccEvidenceLifecycleRightsAndRollback and
// TestAccEvidenceLifecycleCleanupAndRegistry, which runs a cleanup policy
// through the retention module, a registry manifest delete, the CRAN
// archive migration and a root delete. file_events_test.go's
// TestAccEvidenceFileEvents reads every event the world published.
//
// archive_test.go (LIFE-01a, #2781) adds a cold tier and the artifacts and
// retention modules over it, so an archive is a policy's run:
// TestAccEvidenceArchive, a file, an npm version and a policy that keeps
// the trash can; TestAccEvidenceArchiveRestore, through the restorer's
// plan and units; TestAccEvidenceArchiveHidden, the archive searches, a
// run's units and the restore selections; and TestAccEvidenceArchiveExpiry,
// the cold collector's sweep.
//
// docker_test.go (LIFE-01c, #2782) pushes images as a registry client
// does: TestAccEvidenceDockerTagOverwrite, at Tag Retention 1 and 2;
// TestAccEvidenceDockerTagRetention, a moved tag folder and a digest
// folder that was already there; TestAccEvidenceDockerTagDeletedAfterOverwrite,
// another layer set and a list replaced by an image, with a restore and a
// clean; and TestAccEvidenceDockerTagPrefix.
//
// cached_test.go (LIFE-01b, #2783) puts the remote repository in front of
// a scripted upstream that counts its requests, and runs the cache's
// unused clean-up by hand on a clock of its own:
// TestAccEvidenceCachedCreateAndRead, a caller who is no administrator,
// under both of the repository's keys and through a virtual repository,
// with no request to the upstream; TestAccEvidenceCachedOutlivesContent, a
// clean-up and a refetch; TestAccEvidenceCachedMaintenance, zap, expiry,
// Maven's unique snapshot clean-up and the unused clean-up;
// TestAccEvidenceCachedDeletion, a cached file, an evicted path, a folder
// with both, and the repository; TestAccEvidenceCachedNeverFetched; and
// TestAccEvidenceCachedCopy.
//
// onemodel_test.go (GQL-01, #2778) sends the GraphQL queries jf builds:
// TestAccOneModelClientQueries, TestAccOneModelPermissions,
// TestAccOneModelRevoked and TestAccOneModelPages.
//
// entity_test.go (EVD-06, #2774) attaches evidence to entities:
// TestAccEntityEvidenceLifecycle, TestAccEntityRefusesAndCreatesNothing,
// TestAccEntityFirstCreatesRace, creates that all find no placeholder;
// TestAccEntityReservedTypesShareEvidence, an artifact, two package types
// and a build with a slash in its name; TestAccEntityRefusesLaterPhases,
// TestAccEntityRights, TestAccEntityQuery and
// TestAccEntityRevokeIgnoresRequestBody.
package evidence
