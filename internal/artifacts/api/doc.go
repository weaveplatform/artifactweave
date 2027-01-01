// Package api is the artifacts module's published surface for other modules:
// the repository operations they call (Repositories, with RepoFilter and the
// shared names ErrChanged, MsgKeyExists and IsNull), layout checks and bounded
// package-index snapshots and guarded file removal, which API holds as the
// module binds them. It also supplies immutable event facts and secret-free
// project repository projections.
// The repository configuration model is its subpackage repo.
//
// # Role
//
// artifacts module, api layer: what other modules may call. Other modules
// reach artifacts only through this package and its subpackages, and it
// imports only the standard library, kernel and its own repo subpackage (decision
// 0044, dependency rules 5 and 6), so it declares its own types rather than
// naming the module's core or store types: LayoutDefinition mirrors the
// layout engine's Definition and RepoFilter the store's repository filter.
// The repo subpackage imports kernel/antpath, which the api rule allows, so a
// dependency listing of this package shows that kernel package too.
//
// # Inputs
//
// The package declares contracts and immutable facts; their implementations
// consume current authority, transactional context, index identities, bounded
// page requests and descriptive storage facts. The artifacts module implements
// the interfaces:
// internal/artifacts/core/repos's NewRepositories binds Repositories over
// the store and access's Keys and Projects, and artifacts/core/layout's
// Checker implements Layouts; pkgindex.NewReader supplies PackageIndex, and
// removal.New supplies ItemRemoval over the normal item service and current access,
// gc.Policies supplies StoragePolicies over the trash can settings and the
// collector's schedule, and the module binds BundleQueries over the store, the
// access authorizer and the AQL settings.
//
// # Outputs
//
//   - Repositories: reading, listing, creating, updating and deleting
//     repository configurations, requesting a reindex, and the checks and
//     merge rules that every entry point applies before it writes one
//     (Protected, PrepareCreate, CheckMembers, CheckKeypairs,
//     CheckEnvironments, Merge and OwesReindex). RepoFilter narrows a
//     listing.
//   - ErrChanged, MsgKeyExists and IsNull: the sentinel a delete returns when
//     the content changed under it, the message of a create whose key is
//     taken, and the test for a null value in an update body or descriptor,
//     which callers of Repositories use with its results.
//   - Layouts, with LayoutDefinition: the check that configuration runs on a
//     layout definition before it stores it.
//   - PackageIndex: bounded repository/package/version/file snapshots,
//     the versions one file is linked to (VersionsOfFile), and
//     comparator retention cutoffs. Callers hold current authority; snapshots
//     disclose no credentials and never authorize deletion.
//   - PullSource, PullRepository, PullSelection and PullItem: source-bound,
//     bounded remote discovery in canonical paths. Fetch returns PullCached
//     only for persisted verified cache state; PullPublication joins an owner's
//     durable receipt with cache/property effects and the final execution fence.
//     CachedItems/Remove reconcile exact local representations and companions
//     without upstream deletion. ErrPull categories preserve owner causes while
//     keeping other modules independent of artifact implementation errors.
//     Bindings, selected facts and old receipts grant no enduring authority.
//   - StorageUsage supplies canonical logical byte totals. StorageWatch
//     prepares content/ownership accounting before mutation and records actual
//     row deltas for whole-operation quota settlement, without credentials.
//   - ItemRemoval: current credential/native Delete and exact file facts fence
//     normal item/trash/index/event mutations. The owner's selection check and
//     durable acknowledgement join the deletion transaction; failures roll it back.
//   - ItemFeed and ItemChange: each change a client makes to an item,
//     reported with the item's whole state inside the change's transaction,
//     which the federation module's repository stream appends to its outbox
//     (decision 0022). The composite stores hold it (SetItemFeed), so every
//     item service the module builds reports to it.
//   - FederatedItems: another member's change applied to a federated
//     repository in the caller's transaction, with the format's hooks and
//     without being reported back to the ItemFeed.
//   - EvidenceFiles (evidence_files.go), with EvidenceSubject and
//     EvidenceFile: the files evidence is about, found in a local or
//     federated repository or in the member of a virtual one, and the
//     files below EvidenceFolder written, read and removed as the server's
//     own, in the caller's transaction, without a permission check, a
//     format hook, a worker, the trash can or an artifact event, and
//     reported to the ItemFeed. CurrentDigests tells what the files at
//     a repository's paths hold now, which decides whether evidence of a
//     subject is still about its content. BuildOfDocument
//     (build_document.go) reads a build's name and number from the path
//     of its document. IsEvidencePath is the one test of whether
//     a path is in the folder, which the gate, the searches, the build
//     selection and both sides of a push replication share.
//     EvidenceSubjectFolder is the folder that holds a file's evidence,
//     the one rule by which artifacts moves a file's evidence with it and
//     evidence stores it; EvidenceSubjectProperty names the property that
//     holds the path the evidence is about, which artifacts rewrites when
//     the file is copied, moved or restored elsewhere and otherwise never
//     reads. File reads one evidence file's digest, size and properties.
//     PutEntity is the one write outside the folder: an entity's
//     placeholder, at EntityPlaceholder's path below EntitiesFolder, which
//     is an ordinary folder.
//   - EvidenceFileChanged and EvidenceFileEvent (events.go): the internal
//     topic that names an evidence file artifacts wrote, changed or
//     removed while it copied, moved, deleted, restored or purged the file
//     the evidence is about. It says nothing of what happened: the
//     evidence module reads the file's present state.
//   - LeadFiles (lead_files.go), with LeadFile and ErrNoLeadFile: the one
//     file that stands for a package version, found for the caller in the
//     context, who is told of no file they may not read.
//   - BuildSubjects (build_subjects.go): the stored document of one run of
//     a build, as an evidence subject, found for the caller in the context
//     by the build's project, name, number and start time. A run the
//     caller may not read is answered as one that does not exist.
//     BuildRepository names the repository of a project's documents.
//   - ReleaseBundleRepositories, with StoringRepositoryKey and
//     IsStoringRepositoryKey: the storing repositories of release bundles
//     v2 (decision 0046), release-bundles-v2 and
//     <project>-release-bundles-v2. Ensure returns a project's, creating it
//     on first use in a transaction of its own; Find only reads. A key
//     another kind of repository holds is kernel.ErrConflict, an unknown
//     project kernel.ErrNotFound.
//   - BundleItems, with BundlePut: release bundle content placed or removed
//     by SHA-256, or from given bytes (Content) such as a signed manifest,
//     and a stored file read back (Open),
//     for signing and distribution, as an ordinary local change
//     under the bundle-write marker, in the caller's transaction and
//     without a caller permission check (its callers authorise the bundle
//     operation first). ErrNoContent is a checksum no stored blob has.
//     Hold and Release, with BundleContent, reference and unreference
//     content an edge has staged, so garbage collection keeps it and the
//     checksum deploy finds it.
//   - BundleQueries, with BundleItem: a release bundle's items.find query
//     resolved as the caller in the context into the files it selects, with
//     their checksums, sizes and properties, through the same find path as
//     POST /api/search/aql, which the releases module freezes into a bundle.
//     A query over the AQL cap fails rather than being trimmed.
//   - BundleSources, with BundleSource: the files a release bundle v2
//     version is made from, read as the caller in the context. File reads
//     one file of a local or federated repository; Query resolves an
//     items.find query as BundleQueries does and refuses no repository.
//     Build returns one run of a build with its stored document and the
//     files a promotion would move (BundleBuild); Package every file the
//     package index links to a package version (BundlePackage); and
//     ManifestFiles the files a registry manifest links (IsManifest).
//     ProjectOfBuildRepository names the project of a build-info
//     repository key.
//     Each file comes with its repository's package type and class and the
//     time it was last deployed, which settle a collision between two
//     sources. A file that is absent and one the caller may not read both
//     match kernel.ErrNotFound; a repository that cannot be a source
//     matches kernel.ErrInvalid.
//   - StoragePolicies, with StoragePolicy, StoragePolicyChange,
//     StoragePolicyResult and StoragePolicyInvalid: the garbage collection
//     schedule and trash can policy that the configuration descriptor's
//     gcConfig and trashcanConfig apply and export, through the services
//     that own collection and deletion.
//   - API: the contracts as the module binds them, consumed by configuration,
//     retention and the application composition.
//
// # Invariants
//
//   - Repositories methods preserve the error behind them, so callers keep their own
//     wrapping and errors.Is finds the store's sentinels and ErrChanged.
//     Every text (ErrChanged, MsgKeyExists, the validation and layout
//     messages) stays byte-identical, because clients and logs show it.
//     PackageIndex names projection failures while preserving errors.Is.
//   - Every Repositories method that takes a context takes part in the store
//     transaction the context carries, so the configuration descriptor's
//     deletes, writes and reindex requests commit or roll back together
//     (decision 0009).
//   - LayoutDefinition and RepoFilter have the fields of the types they
//     mirror, in the same order and of the same types, so the module
//     converts them with plain conversions that stop compiling if either
//     side changes.
//
// # References
//
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md,
//     "Public types and published api surface" (artifacts/api publishes
//     repo, Repositories and Layouts, and no Settings), "Dependency rules"
//     and "Names the migration introduces".
//   - Target layout: docs/research/architecture-options/5-modular-monolith.md,
//     "Full package tree" (artifacts/api), "Package mapping"
//     (internal/artifacts/core/repos published as api.Repositories) and
//     "Package mapping" (the layout engine published through api.Layouts).
//   - Decision 0003: docs/research/decisions/0003-repository-model.md
//     (validation, defaults and protected keys stay in the module; the api
//     only exposes them).
//   - Decision 0009: docs/research/decisions/0009-configuration-as-code.md
//     (the descriptor and the REST APIs call the same operations; a null
//     deletes an element).
//   - Decision 0013: docs/research/decisions/0013-projects-and-environments.md
//     (a repository's environments).
//   - Decision 0040: docs/research/decisions/0040-terraform.md (the reindex
//     an update that sets terraformType owes).
//   - Plan: docs/implementation/plan.md#p9d-modular-monolith-migration, epic
//     ART (https://github.com/weaveplatform/artifactweave/issues/941).
//   - https://github.com/weaveplatform/artifactweave/issues/1009 and
//     https://github.com/weaveplatform/artifactweave/issues/1094 (API)
//
// # Status
//
// P23 LIFE-02 (#2784): EvidenceVerdictProperty, the one property of an
// evidence file a federated member keeps to itself; ItemChange.KeepEvidence
// and FederatedItems.Delete's keepEvidence; FederatedPasses and
// FederatedPass, the order of a full synchronisation; EvidenceFiles.Open and
// SetProperties serve the evidence module's judgement of a member's
// document.
//
// Repositories, Layouts and API implemented in P9d. Not created, because no
// other module calls them today (decision 0044): the target layout's Items,
// Packages, Builds and Search; the deploy gates of P17; and
// Repositories.SetProject, which a project attach will call (P11). The
// artifacts settings are not published here (decision 0044). P11 events.go
// publishes typed artifact/property, Docker and build topics and immutable
// fact values, independently of vendor webhook envelopes.
// P11 ItemRemoval supplies retention's guarded deletion boundary; retention
// retains policy interpretation, run state and reporting. ItemFeed and
// FederatedItems implemented P13 (FED-02, issue #1931). BundleQueries
// implemented P15 (RB-02, issue #2082) by internal/artifacts's binding over
// core/search's BundleQuery. ReleaseBundleRepositories implemented P24
// (FND-03, issue #2835). BundleItems implemented P15 (RB-04, issue
// #2083); its DeleteFolder by RB-06 (#2089), Hold and Release by
// DIST-03 (#2095), and PruneFolder by DIST-06 (#2100). P24 RB-01 (issue
// #2839) adds its Open, and EncodeBuildSegment and BuildDocumentPath, the
// writer BuildOfDocument reads back (TestUnitBuildDocumentPath). RB-02
// (issue #2840) adds BundleSources (TestUnitBundleSourcesFile), and RB-03
// (issue #2841) its Build, Package and ManifestFiles with
// ProjectOfBuildRepository (TestUnitProjectOfBuildRepository,
// TestUnitBundleSourceIsManifest and TestUnitBundleSourceErrors). RB-04
// (issue #2842) adds ManifestAnnotations and ManifestOf, by which the
// releases module decides a property change on a version's signed
// statement (TestUnitManifestOf). PRO-02 (issue #2846) adds ItemProtector,
// Protection and ProtectedError (protection.go): the releases module
// answers which files a live promotion holds, internal/app registers it,
// and the item service asks inside the transaction of each write and
// removal. PRO-03 (issue #2847) adds ManifestPath, which ManifestOf reads
// back. EvidenceFiles
// implemented P23 (FND-03, issue #2763), its LockSubject by EVD-01 (issue
// #2767), and LeadFiles P23 (EVD-02, issue #2770). EVD-04 (issue #2772)
// adds EvidenceFiles.CurrentDigests, PackageIndex.VersionsOfFile and
// BuildOfDocument. EVD-03 (issue #2771) adds BuildSubjects. LIFE-01 (issue
// #2780) adds EvidenceFiles.File, EvidenceSubjectFolder,
// EvidenceSubjectProperty and the EvidenceFileChanged topic. EVD-06 (issue
// #2774) adds EvidenceFiles.PutEntity, EntityPlaceholder and
// BuildSubjects.BuildRepository.
// Gate (hooks.go), the download gates, implemented P17 (HOOK-01, #2256): the
// contract the item kit, the protocols and the registry ask before they send
// an item, its payload types and the X-JFrog-Worker-Warning carrier; the
// workers module implements it (workers/core/gate) and internal/app registers
// it. The write gates, implemented P17 (HOOK-03, #2258): BEFORE_UPLOAD and
// BEFORE_CREATE, their payloads (hooks_upload.go) and GateClient, the write
// request's headers and base URL the item services read below the handler.
// GateHeaders also drops X-Api-Key and X-NuGet-ApiKey. The copy, move and
// delete gates, implemented P17 (HOOK-04, #2259): BEFORE_COPY, BEFORE_MOVE
// and BEFORE_DELETE and their payloads (hooks_transfer.go), and
// PropertyReader, which the AFTER_COPY and AFTER_MOVE inputs read. The
// property gates, implemented P17 (HOOK-05, #2260): BEFORE_PROPERTY_CREATE
// and BEFORE_PROPERTY_DELETE and their payloads (hooks_property.go);
// PropertyReader reads a remote cache's items too, for the
// AFTER_PROPERTY_CREATE input's values.
// The repository gates, implemented P17 (HOOK-06, #2261): BEFORE_REPO_CREATE,
// BEFORE_REPO_UPDATE and BEFORE_REPO_DELETE and RepositoryPayload
// (hooks_repository.go), and the repository.created, .updated and .deleted
// topics with RepositoryEvent (events.go).
// The build-info gate, implemented P17 (HOOK-07, #2262):
// BEFORE_BUILD_INFO_SAVE, BuildInfoPayload and JFrog's DetailedBuildRun
// derived from a document (hooks_build.go), and BuildDocuments, which the
// AFTER_BUILD_INFO_SAVE input reads.
// The replication gates, implemented P17 (HOOK-12, #2267): the five
// BEFORE_*_REPLICATION actions and ReplicationPayload
// (hooks_replication.go), which federation's push replication asks through
// the same Gate, and GateDecision.Warned, the keys of the workers that
// warned, which it logs having no client to tell.
// The download after-actions, implemented P17 (HOOK-09, #2264): AfterHook,
// AfterRequest and AfterDownloadPayload (hooks.go), the contract the
// download routes hand AFTER_DOWNLOAD and AFTER_DOWNLOAD_ERROR to, since a
// download has no event; the workers module implements it
// (workers/core/afteraction) and internal/app registers it.
// The remote gates, implemented P17 (HOOK-10, #2265): RemoteHooks,
// RemoteRequest, RemoteDecision and the remote payloads
// (hooks_remote.go), which the remote retrieval policy runs around its
// upstream requests; the workers module implements it (workers/core/gate,
// remote.go) and internal/app registers it. GateClient carries the
// downstream request's method, URI and client address for them. HOOK-11
// (#2266) added the four ALT_ actions, RemoteDecision.ModifiedRepoPath,
// GateDecision.ModifiedBy and RemotePathPayload.
//
// # Testing
//
//   - TestUnitIsNull: null with and without surrounding white space, and
//     values that are not null.
//   - TestUnitBuildOfDocument: a build document's path, escaped names,
//     and the paths that are not one.
//   - The implementations are tested where they live:
//     internal/artifacts/core/repos's TestUnitRepositories* tests, one per
//     Repositories method, and artifacts/core/layout's
//     TestUnitLayoutCheckerMatchesCompile.
//   - TestUnitGateWarningCarrier, TestUnitGateRefusalIsForbidden and
//     TestUnitGatePayloadParts: the warning header, a refusal as
//     kernel.ErrForbidden, and the payload parts the gate sends.
//   - TestUnitDetailedBuildRun and TestUnitBuildTextHelpers: a document's
//     DetailedBuildRun, every member and loose JSON types.
package api
