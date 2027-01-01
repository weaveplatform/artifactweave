// Package releaseshttp serves the releases endpoints: release bundles in
// Artifactory, the distribution service and the lifecycle API.
//
// # Role
//
// releases module, adapter layer (HTTP). The package is named releaseshttp so
// that it does not shadow net/http.
//
// # Inputs
//
// Requests through the generated strict servers: the distribution
// specification's operations (DistributionAPI), the releasebundles
// operations of the Artifactory specification (ReleaseBundlesAPI) and the
// lifecycle specification's (LifecycleAPI; target layout, "Generated code
// and API specifications").
//
// # Outputs
//
//   - Distribution metrics: a system metrics reader receives the instance’s jfds_ families
//     in Prometheus text, or an empty response when collection is disabled.
//   - DistributionAPI: the Distribution system operations (info, ping and
//     the settings), over core/distribution's System. Info and ping read
//     the metadata store's health; the settings are an administrator's.
//   - DistributionAPI's release bundle v1 version operations, over
//     core/bundlev1's Service: create (201, a dry run 200), update, the
//     reads, the newest-first lists paged by start_pos with a Link to the
//     next page, and the deletes, all an administrator's.
//   - Signing (sign.go): sign, and create or update with sign_immediately,
//     answering the canonical manifest's SHA-256 in X-Checksum-Sha256,
//     which HEAD repeats; the jose form (compact JWS) and the jws form
//     (its flattened JSON) of a signed version, 404 for an OPEN one. The
//     X-GPG-PASSPHRASE header wins over the stored passphrase and is
//     never echoed. A service that cannot sign answers 501.
//   - DistributionAPI's seven keys/pgp operations, over core/signing's Keys:
//     the default key (404 without one), upload in the wrapped or the flat
//     form answering the propagation report, the alias list with
//     {alias, default, passphrase}, and read, rename (alias, or new_alias
//     when alias is absent) and delete by alias, and keys/pgp/propagate
//     (one alias, or every key with all=true) answering the report, all an
//     administrator's.
//     Answers are built from a key's alias, public half and flags, never
//     its private half or passphrase.
//   - DistributionAPI's distribution operations (distribute.go), over
//     core/distribution's Distributor: distribute (a dry run 200 with the
//     selected sites, otherwise 202 with {"id"} and the sites), abort (202
//     with the edges signalled, 204 when nothing was active), edge_nodes,
//     the three list reads in the older DistributionStatus object per
//     tracker and the tracker-id read in the union of that object and
//     DistributionProgress. A refusal answers its 400 or 404 with the
//     reason; without the Distributor every one answers 501.
//   - DistributionAPI's dynamic distribution and maintenance operations
//     (maintenance.go), over the Distributor and an administrator's only:
//     dynamic/distribute (202 with {"id"}, the sites and the generated name
//     and version; 501 when the module cannot sign), the token issue, the
//     execution of UNLOCK_STUCK or STOP_ALL with the token as a plain-text
//     body (dryRun true by default, 202 with the action's report), the stuck
//     list and distributeByLastDays (200 with the triggered versions).
//   - DistributionAPI's security operations (security.go), over Security:
//     the destination permissions, projections of the Access permissions'
//     destination sections through access/api's DestinationPermissions,
//     and the token issue, refresh, list and revoke, ordinary access tokens
//     through access/api's Tokens marked with distribution.TokenDescription.
//     The permissions, the list and the revocation are an administrator's.
//   - PublicRoutes: token creation, which a refresh grant reaches without
//     credentials.
//   - ReleaseBundlesAPI: the Artifactory-side partial.
//   - Its bundle view (artifactory_bundles.go) over core/bundlev1's View,
//     all an administrator's: the lists by side (type, target by default,
//     400 otherwise) grouped by name and of one name, each version with its
//     view status; one version as its decoded manifest or, with format=jws,
//     its stored compact JWS (application/jose, 404 while it holds none);
//     and the source delete, 200 text/plain.
//   - Its eight bundle retention v1 operations over core/retention's
//     Service, all an administrator's: the configuration and its
//     enablement, keep marks, the report and audit paged by offset with a
//     total and a Link to the next page, and delete; keep, report, delete
//     and audit answer 405 while retention is disabled.
//   - KeepsSettingsBody, the request rule that keeps a settings update's raw
//     body so that an unknown field is refused, and the retention enable
//     body so that a missing enable is refused, and KeepsSearchQuery, which
//     keeps the lists', the report's and the audit's raw query for their
//     Link.
//   - apiError answers a kept version's direct delete while retention is
//     enabled with 403, and retention while disabled with 405.
//   - LifecycleAPI (lifecycle.go): an operation without a handler answers
//     the generated 501. lifecycle_signature.go serves the signature read,
//     GetBundleVersionSignature: the bytes of a version's
//     release-bundle.json.evd as they are stored, after Read on the bundle;
//     404 "Path not found: <repository>/<name>/<version>/
//     release-bundle.json.evd" without the file. Its allow answers a
//     refusal of the authority as 401 without a user and 403 with one.
//     lifecycle_create.go serves the create, CreateBundleVersion: the
//     request's form is checked first (400 with the captured texts), then
//     Read and Write on the bundle, then core/bundlev2's Service creates the
//     version; 201 when the request waited for the copy (async=false), 200
//     otherwise and for a dry run. The request names one source with
//     source_type and source or several in sources, never both; a build's
//     build_started is read in the build-info form or as epoch
//     milliseconds, and a source bundle's project from project_key or, as
//     jf sends it, project. Its filters are conditions, at most 50 in each
//     list. A dry run answers the files the version would hold and their
//     totals. lifecycle_draft.go serves UpdateBundleVersion, which adds
//     sources to a draft and answers 200, with the number of files added
//     when the request waited or was a dry run, and
//     FinalizeBundleVersion, which signs a draft and answers 200; a
//     version that is no draft is 403 in each operation's captured words.
//     CreateBindingError wraps the generated server's binding error
//     handler for what is refused before a handler runs: the captured 400
//     of malformed JSON for a body that does not decode.
//     lifecycle_query.go's BundleQuery runs before the generated server
//     binds a release bundle request and rewrites its boolean query
//     parameters as captured: "true" in any letter case is true, an empty
//     value is the default and anything else is false, so none is
//     refused. lifecycle_status.go serves the status
//     read, GetBundleVersionStatus: the version's status and, when it has
//     any, its messages, after Read on the bundle.
//     lifecycle_promotion.go serves the promotion of a version,
//     CreatePromotion, whose form it checks before core/lifecycle's
//     Service is asked, and the six promotion reads. lifecycle_rollback.go
//     serves DeletePromotion and RollbackPromotion, whose status depends on
//     async alone: both have finished their work when they answer. The read of the
//     promotions that list a file takes a repository path of any depth,
//     which the generated server cannot route, so RegisterRoutes mounts it
//     by hand. Its
//     scope gives every handler the storing
//     repository and the project of a request: repository_key as sent,
//     else <project>-release-bundles-v2, else release-bundles-v2; the
//     project is the project parameter and never read out of the key.
//
// The partials are composed into the app router's strict servers at depth
// 1, over the generated stubs (decision 0044, composition and HTTP). Their
// zero values answer 501, which is what a router built without the module
// mounts. Errors map through apiError, and the envelope follows the path:
// Distribution under /distribution, Artifactory under /artifactory and
// /lifecycle.
//
// # References
//
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Full package
//     tree", and "Generated code and API specifications".
//   - Plan:
//     docs/implementation/plan.md#p15-release-bundles-v1-and-distribution,
//     #p24-lifecycle-and-release-bundles-v2.
//   - Context map: the releases row, restated in the module root's doc.go;
//     https://github.com/weaveplatform/artifactweave/issues/958 holds the
//     map.
//   - Decision 0023:
//     docs/research/decisions/0023-release-bundles-and-distribution.md.
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md,
//     "Composition and HTTP".
//   - Decision 0046:
//     docs/research/decisions/0046-release-bundles-v2-and-lifecycle.md.
//   - Research 47: docs/research/47-release-lifecycle.md.
//
// # Status
//
// RUN-02 (#2363) applies the configured management body limit to release-bundle imports.
// P18 serves authenticated Distribution metrics.
//
// P18 create and update return the resolved specification, source paths and byte total.
//
// P15: the Distribution system operations (RB-01), the release bundle v1
// versions (RB-03), the Distribution permissions and tokens (RB-09,
// #2091), the signing key operations (KEY-03), bundle retention v1
// (RET-01, #2092), the Artifactory bundle view (RB-06, #2089), signing
// (RB-05), key propagation (KEY-04, #2096) and distribution with its
// trackers (DIST-05, #2099), remote delete from the edges (DIST-06,
// #2100), and export and import (RB-07, #2098) in export.go. A token
// worker's refusal of the token routes answers 403 with its message
// (HOOK-08, #2263).
//
// P24: LifecycleAPI and its scope (FND-01, #2833); the Lifecycle operations
// are specified and answer 501 until their tickets. RB-01 (#2839) serves
// the signature read (TestUnitLifecycleSignature; internal/app's
// TestAccBundleV2SignatureRead on SQLite and PostgreSQL). RB-02 (#2840)
// serves the create from artifacts and from an AQL query and the status
// read (TestUnitLifecycleCreateForm, TestUnitLifecycleCreateAnswers,
// TestUnitLifecycleStatus, TestUnitLifecycleCreateBindingError and
// TestUnitLifecycleBundleQuery; the
// TestAccBundleV2Create suites of test/server/releases over the in-memory
// store, SQLite and PostgreSQL). RB-03 (#2841) serves the create from
// builds, packages and release bundles and from a list of sources
// (TestUnitLifecycleCreateSources; the TestAccBundleV2From,
// TestAccBundleV2SourcesMixed, TestAccBundleV2ManifestResolution and
// TestAccBundleV2ClientBodies suites of test/server/releases). RB-04
// (#2842) serves the record of a version and of the latest one, the
// existence check, the lists of versions, names and groups, the search by
// a file, and the tag (lifecycle_read.go, lifecycle_list.go and
// lifecycle_tag.go; TestUnitLifecycleReadsWithoutService,
// TestUnitLifecycleReadFaults, TestUnitLifecycleReadAnswers and
// TestUnitLifecycleTagBindingError; the suites of read_test.go and
// annotate_test.go in test/server/releases). A refused parameter answers
// before the permission is asked, in the words research 47 captured
// ("Reads"). RB-05 (#2843) serves the update and the finalize of a draft
// (lifecycle_draft.go), filters on a create and the body of a create's dry
// run (TestUnitLifecycleDraft and TestUnitLifecycleDraftForm; the suites
// of draft_test.go in test/server/releases). RB-06 (#2844) serves the
// delete of a version, the list of deleted versions and the restore
// (lifecycle_delete.go; TestUnitLifecycleDelete and
// TestUnitLifecycleDeleteForm; the suites of delete_test.go in
// test/server/releases). The delete reads no body, and BundleQuery takes
// the body away before the binding, so that one that is no JSON is not
// refused (TestUnitLifecycleDeleteBody): the delete from edges that a body
// with distribution_rules asks for is DST-03's (#2852). PRO-01 (#2845)
// serves the promotion and its reads (lifecycle_promotion.go;
// TestUnitLifecyclePromoteForm, TestUnitLifecyclePromoteAnswers,
// TestUnitLifecyclePromotionLists, TestUnitLifecyclePromotionRecord,
// TestUnitLifecyclePromotionsByStage, TestUnitLifecyclePromotionsByArtifact,
// TestUnitLifecyclePromotionOrder and
// TestUnitLifecyclePromotionsWithoutService). PRO-02 (#2846) serves the
// delete of a promotion and the rollback (lifecycle_rollback.go and its
// tests; promotion_remove_test.go in test/server/releases).
package releaseshttp
