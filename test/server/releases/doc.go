// Package releases qualifies the release bundle v2 operations of the
// Lifecycle service through the assembled application router, over the
// releases module built on the suite's own store.
//
// # Role
//
// Server-assembly tests owned by shared CI in test_ownership.json.
//
// # Inputs
//
// The production router from test/server/support/harness over isolated
// in-memory, SQLite and PostgreSQL metadata stores, with a blob store and
// the access and artifacts modules over the same store. The world builds
// the releases module itself (worldDeps holds the one Deps literal) and
// passes it to the router, with a work queue the test runs on demand, so a
// version's copy happens when a test says. Its users are the seeded
// administrator, releaser (Read and Write on release bundles, Read on the
// source repositories), partial (the same on release bundles, and Read on
// one folder of one source repository) and reader (Read on a source
// repository and nothing on release bundles). Its repositories are two
// local ones, a federated one and a remote one with a cached file. A test
// may replace a dependency of the module before it is built, to fail a
// store write or to hold a request at a chosen point. The module deletes
// and purges by the world's clock, which stands still until a test moves
// it, and reads the retention from the artifacts module's storage policy.
// The promotion suites add, through the stage, lifecycle and repository
// APIs a user has, the global stage QA, a lifecycle of DEV, QA and the
// release stage PROD, and the repositories assigned to them, and run the
// promotion work on demand as they run a version's copy.
//
// # Outputs
//
// Assertions on the answer to each request and on what it left: the
// version's record and files, the signed statement read back from the
// storing repository and verified, the copies under the version's folder,
// the storing repository and the default key pair a first create makes, and
// that a refusal leaves none of them, or exactly the FAILED record research
// 47 captured. The delete suites also count the references of a version's
// content in the blob index and run garbage collection passes, to show
// that a deleted version's holds are what keeps its content. The promotion
// suites assert what each target repository holds, file by file with its
// properties, the promotion's record and rows, and the version's stage and
// release status.
//
// # References
//
//   - api/src/lifecycle/paths-releasebundles.yaml.
//   - api/src/lifecycle/paths-promotion.yaml.
//   - docs/research/47-release-lifecycle.md.
//   - api/src/onemodel/paths-graphql.yaml.
//   - Decision 0046: docs/research/decisions/0046-release-bundles-v2-and-lifecycle.md.
//   - https://github.com/weaveplatform/artifactweave/issues/2840.
//   - https://github.com/weaveplatform/artifactweave/issues/2841.
//   - https://github.com/weaveplatform/artifactweave/issues/2842.
//   - https://github.com/weaveplatform/artifactweave/issues/2843.
//   - https://github.com/weaveplatform/artifactweave/issues/2844.
//   - https://github.com/weaveplatform/artifactweave/issues/2845.
//   - https://github.com/weaveplatform/artifactweave/issues/2846.
//   - https://github.com/weaveplatform/artifactweave/issues/2847.
//   - https://github.com/weaveplatform/artifactweave/issues/2859.
//
// # Status
//
// P24 RB-02 (#2840): the create from artifacts and from an AQL query, and
// the status read. RB-03 (#2841): the create from builds, packages and
// release bundles, from a list of sources, and with the files a registry
// manifest links. RB-04 (#2842): the reads, lists and tags of versions and
// the properties of a version's signed statement. RB-05 (#2843): drafts,
// their update and finalize, and filters. RB-06 (#2844): the delete, the
// deleted list, the restore, the purge and a deleted storing repository.
// PRO-01 (#2845): the promotion of a version to a stage, its refusals,
// targets, overwrite strategies, move, permissions, failure and resumption,
// the promotion of a draft, and the six promotion reads. What protects a
// promoted file from deletes, deploys, copies, moves and package routes,
// and what removes the protection: the delete of a promotion, a rollback
// and the delete of the version. PRO-03 (#2847): evidence about a version,
// by its path, its entity and a prepare, and the evidence a promotion
// leaves and its removal. GQL-01 (#2859): a version, its files, its builds
// and their evidence over GraphQL, and the search for the evidence of a
// version by its entity.
//
// # Testing
//
// Every suite runs through overStores: the in-memory store and, through
// sqltest.RunModule with owned scratch schemas, SQLite and PostgreSQL.
// create_test.go: TestAccBundleV2CreateFromArtifactsAndAQL,
// TestAccBundleV2CreateRefusals, TestAccBundleV2CreateFailedVersion,
// TestAccBundleV2CreateConflict, TestAccBundleV2CreateCollision,
// TestAccBundleV2CreateFailFastAndDryRun, TestAccBundleV2FailFast,
// TestAccBundleV2BooleanParameters, TestAccBundleV2CreateInProject,
// TestAccBundleV2CreateSurvivesSourceDeletion, TestAccBundleV2CreateRights
// and TestAccBundleV2CreateFirstKeyConcurrent. draft_test.go:
// TestAccBundleV2DraftCreate, TestAccBundleV2UpdateAddsSources,
// TestAccBundleV2UpdateCollisionFilterAndFailure, TestAccBundleV2Finalize,
// TestAccBundleV2DraftRefusals, TestAccBundleV2DraftHoldsDeletedSource,
// TestAccBundleV2UpdateConcurrent, TestAccBundleV2UpdateWaitTimesOut,
// TestAccBundleV2FinalizeConcurrent, TestAccBundleV2DraftRights,
// TestAccBundleV2CreateFilters, TestAccBundleV2CreateDryRun,
// TestAccBundleV2FilterPaths and TestAccBundleV2FiltersBeforeCollisions.
// delete_test.go: TestAccBundleV2Delete, TestAccBundleV2DeletedList,
// TestAccBundleV2Restore, TestAccBundleV2RestoreRefusals,
// TestAccBundleV2DeleteGivenUp, TestAccBundleV2DeleteKeepsDerivedBundle,
// TestAccBundleV2PurgeDeleted,
// TestAccBundleV2StoringRepositoryDeleted and TestAccBundleV2DeleteRights.
// They empty the trash can after a delete: a deleted folder waits there
// with its content referenced, and the suites show that the version's own
// holds keep the content, not the trash can.
// TestAccBundleV2UpdateWaitTimesOut asks the handlers directly for a draft
// that another transaction holds: over HTTP a request's authentication
// reads the same store, and on the in-memory store and a one-connection
// SQLite it would wait for that transaction with nothing to end its wait.
// sources_test.go:
// TestAccBundleV2FromBuild, TestAccBundleV2FromBuildOfProject,
// TestAccBundleV2FromBuildRefusals, TestAccBundleV2FromBundles,
// TestAccBundleV2FromPackage, TestAccBundleV2SourcesMixed,
// TestAccBundleV2ManifestResolution and TestAccBundleV2ClientBodies, the
// last over the bodies in testdata as jf sends them. foundation_test.go:
// TestAccBundleV2Foundation, the row and the file of a version in one
// transaction and neither after a failure in it. read_test.go:
// TestAccBundleV2ReadVersion, TestAccBundleV2ListVersions,
// TestAccBundleV2Latest and TestAccBundleV2NamesAndGroups. annotate_test.go:
// TestAccBundleV2Existence, TestAccBundleV2SearchByArtifact,
// TestAccBundleV2Tag, TestAccBundleV2Properties and
// TestAccBundleV2ReadRights. promote_test.go: TestAccPromoteAnswers,
// TestAccPromoteRefusals, TestAccPromoteTargets,
// TestAccPromoteStagesAndReleaseStatus, TestAccPromoteConcurrent,
// TestAccPromoteOverwriteStrategies, TestAccPromoteMove,
// TestAccPromotionReads, TestAccPromotePermissions,
// TestAccPromoteFailureAndResume, TestAccPromoteAfterSourceDeleted,
// TestAccPromoteFinalizesDraft and TestAccPromoteDraftSnapshotFailure.
// promotion_remove_test.go: TestAccProtectedFileDelete,
// TestAccProtectedFileDeploy, TestAccProtectedFileTransfer,
// TestAccSourceFileNotProtected, TestAccProtectedPackageFile, and the
// TestAccPromotionDelete and TestAccPromotionRollback suites.
// evidence_test.go: TestAccEvidencePrepareReleaseBundle,
// TestAccEvidenceOnReleaseBundle, TestAccEvidenceReleaseBundleRefusals,
// TestAccEvidenceReleaseBundlePermissions and
// TestAccAQLFindsReleaseBundleManifest. promotion_evidence_test.go: the
// TestAccPromotionEvidence suites, TestAccPromotionWithoutEvidence,
// TestAccPromotionLifecycleAgrees,
// TestAccReleaseBundleEvidenceRemovedWithVersion,
// TestAccGeneratedEvidenceIsNotRejudged and
// TestAccGeneratedFlagIsNotClientSettable. onemodel_test.go:
// TestAccOneModelReleaseBundleJFQuery, TestAccOneModelReleaseBundleRepository,
// TestAccOneModelReleaseBundlePermissions,
// TestAccOneModelReleaseBundleArtifactPages,
// TestAccOneModelReleaseBundleHasEvidence, TestAccOneModelReleaseBundleBudget,
// TestAccOneModelSearchEvidenceByReleaseBundle and
// TestAccOneModelReleaseBundleErrorsAnswer200.
// TestAccPromoteFailureAndResume and TestAccPromoteDraftSnapshotFailure
// replace the module's BundleItems by one whose Put a test can fail. The
// wiring of the module in
// internal/app/modules.go is not covered here; internal/app's status and
// permission tables send the same operations through the application's own
// modules, and its TestAccBundleV2StoringRepositoryDeletedInApp deletes a
// storing repository through them.
package releases
