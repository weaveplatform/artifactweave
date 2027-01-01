// Package artifacts is the artifacts module's root: its settings, which app
// derives from the configuration, and its constructor, New(Deps), with the
// module's background wiring, the remote sources and the garbage collection
// loop. It constructs and binds; the module's rules are in artifacts/core.
//
// # Role
//
// artifacts module, module root. Only app imports a module root; other
// modules reach artifacts through artifacts/api (decision 0044, dependency
// rules). No package of the module imports its root either, so app hands
// each setting to the code that reads it as a value.
//
// # Inputs
//
//   - Settings: app/config's Artifacts accessor builds them from the
//     configuration's download, search, aql_timeout, build, deploy, npm,
//     cran, huggingface, maven, nuget, remote, gc, virtual, conda, helm and
//     pypi sections.
//   - Deps, which app passes New: the metadata store, the hot tier's blob
//     store, the keyring (nil without a master key), which New adds to the
//     formats' settings for the Terraform backend, the access module's API,
//     the work queue, the garbage collector app builds over its multipart
//     and registry upload services, the Settings, the logger, and
//     PrepareNIMModelUpload, NIM's upload preparation, which lives in an
//     ecosystem http package that the module root may not import, and
//     Releases, the releases module's store-only BundleReader for the AQL
//     release domains, which ReleaseBundles hands the router.
//
// # Outputs
//
//   - Settings, one field per configured value that the module's code
//     reads, named as that code names it, and the formats' settings.
//   - Module, built by New: API, the module's artifacts/api surface
//     (Repositories, Layouts and StoragePolicies, the gcConfig and
//     trashcanConfig policy; FederatedItems, BundleItems and EvidenceFiles,
//     bound over the module's item service in bind_federated.go,
//     bind_bundle_items.go and bind_evidence_files.go; LeadFiles, bound
//     over the store in bind_lead_files.go; BuildSubjects, bound over the
//     store and EvidenceFiles in bind_build_subjects.go; and
//     BundleQueries, release bundle queries over the AQL settings);
//     RegisterWork, which registers the item
//     service's derived work and cache maintenance with the work queue and
//     creates the collector's default Quartz schedule; OpenRemoteSources,
//     which opens the remote policies, the Maven eager-companion queue and
//     both Smart Remote runtimes; ScheduleHandlers, which binds the
//     collector to the shared scheduler; Close, which stops what
//     OpenRemoteSources started; and the accessors that the router and the
//     Debian snapshot work take: FormatSettings, GC, RemoteHTTP,
//     RemoteSources, RegistrySources, RemoteStatus and MavenEager.
//   - Deps, and StoragePoliciesOf, the StoragePolicies binding over a store
//     alone, for config apply and the bootstrap descriptor.
//   - LeadFilesOver, the LeadFiles binding over a store alone, for a router
//     assembled without the module, and BuildSubjectsOver, the
//     BuildSubjects binding over a store and an EvidenceFiles binding.
//
// # Invariants
//
//   - New does no I/O: it binds and builds, and the store, the network and
//     the file system are reached only by the methods app calls after it.
//     It refuses only Deps without a store.
//   - app calls RegisterWork and OpenRemoteSources in OpenRuntime's order,
//     and binds ScheduleHandlers, after the work queue opens and before it
//     and the scheduler run: a work kind with no handler waits (decision
//     0033), and the loops must start last so a failed start closes
//     everything it opened.
//   - The persisted work kinds remote.smart and remote.smart.registry stay
//     byte for byte: queued jobs must find their handler.
//   - The root holds no rule (docs/implementation/repo-layout.md, "Where
//     new code goes"): who may read, remove or transfer, how a project
//     share narrows a request and when a remote read is superseded or
//     denied are decided in artifacts/core, and the root binds those
//     decisions to the contracts and services that ask them. Every file
//     here is module.go, module_*.go, bind_*.go, metrics*.go or doc.go,
//     which TestUnitModuleRootsHoldNoRules checks.
//
// # References
//
//   - Context map, artifacts row, as
//     https://github.com/weaveplatform/artifactweave/issues/958 records it:
//     owns repositories of every class, items, content, trash, garbage
//     collection, package index, the 49 ecosystems, remote retrieval, virtual
//     resolution, build info, AQL and searches; phases P3 to P10 and P28.
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Full package
//     tree" ("Full package tree": module.go), "Remote and virtual
//     repositories", and "Composition root" (app's gc.go becomes Start, app's
//     remote.go the module's wiring of remote sources).
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md, "Public
//     types and published api surface" (artifacts/api has no Settings),
//     "Composition and HTTP" (one New(Deps) per module, constructors do no
//     I/O, per-module settings are accessor methods on app/config.Config),
//     "Dependency rules", rule 7 (only app wires modules), and "Names the
//     migration introduces" (RegisterWork, OpenRemoteSources and the
//     accessors; the Routes the target names is not created in P9d).
//   - Decision 0009: docs/research/decisions/0009-configuration-as-code.md
//     (the application configuration the settings come from).
//   - Decision 0004:
//     docs/research/decisions/0004-storage-sql-metadata-and-blobs.md.
//   - Decision 0007: docs/research/decisions/0007-remote-repositories.md.
//   - Decision 0008: docs/research/decisions/0008-virtual-repositories.md.
//   - Decision 0010: docs/research/decisions/0010-retention-trash-and-gc.md
//     (scheduled garbage collection under the storage-gc lease, on the
//     descriptor's gcConfig.cronExp since P12 CFG-05,
//     https://github.com/weaveplatform/artifactweave/issues/1829).
//   - Decision 0032: docs/research/decisions/0032-package-format-handlers.md.
//   - Decision 0033: docs/research/decisions/0033-persistent-work-queue.md.
//   - Plan: docs/implementation/plan.md#p9d-modular-monolith-migration,
//     #p3-repositories-generic-artifacts-cli-aql-shape,
//     #p10-virtual-repositories,
//     #p28-existing-ecosystem-and-core-api-completion. P3 to P10 built the
//     module's packages.
//   - https://github.com/weaveplatform/artifactweave/issues/1093 (the
//     settings) and https://github.com/weaveplatform/artifactweave/issues/1094
//     (the constructor and the background wiring).
//
// # Status
//
// P23 LIFE-02 (#2784): the FederatedItems binding passes a removal's
// keepEvidence to the item service (bind_federated.go).
//
// P18 records upstream exchanges, completed remote reads and circuit state.
//
// Implemented in P18 (SEC-06). Remote source resolution receives the runtime’s outbound CRL set.
//
// P18 supplies the shared metric provider to this module. OBS-04 registers
// storage snapshot and application disk measurements on that provider.
//
// Implemented P9d: the module settings, New and Module, with the remote
// wiring and the garbage collection loop moved from app. P12 CFG-05 replaced
// the loop's fixed interval with the shared Quartz scheduler. The module's routes
// stay in the server; the multipart upload service and the garbage
// collector stay built by app. P15 RB-02 (#2082) binds BundleQueries, and
// RB-04 (#2083) binds BundleItems, the release bundle content writes.
// P24 RB-01 (#2839) adds its Open, the read of a stored file
// (TestUnitBundleItemsOpen). RB-02 (#2840) binds BundleSources
// (bind_bundle_sources.go), the files a release bundle v2 version is made
// from, over the same query settings as BundleQueries. RB-03 (#2841) adds
// its Build, Package and ManifestFiles, over the build service, the lead
// files with the package index, and the registry service
// (TestUnitBundleSourcesBuild, TestUnitBundleSourcesPackage and
// TestUnitBundleSourcesManifestFiles).
// DIST-02 (#2094) applies the edge role: the repositories binding's
// refusals, the remote policies' and EnsureEdgeUploads at start. P17
// HOOK-07 (#2262) binds BuildDocuments (bind_build_documents.go), a run's
// build-info document for the workers module's AFTER_BUILD_INFO_SAVE input;
// internal/app's TestAccWorkersBuildInfoOverStores reads it.
//
// P37 CLONE-01 (#2395): BundleItemsOver gives the clone command the bundle
// item adapter over a store and item service it opened itself.
//
// P24 FND-03 (#2835) binds ReleaseBundleRepositories
// (core/repos, storing.go): the storing repositories of
// release bundles v2, found and, on first use, created through the
// Repositories binding as the system, in a transaction of the binding's
// own (decision 0046).
//
// P23 FND-03 (#2763) binds EvidenceFiles (bind_evidence_files.go): the
// evidence module's reads of the files evidence is about and its writes
// below a repository's .evidence folder, which no client request writes.
// EVD-02 (#2770) binds LeadFiles (bind_lead_files.go) over core/leadfile.
// EVD-01 (#2767) adds LockSubject to that binding, the subject read that
// holds the file's row lock for a create's transaction, and
// EvidenceFilesOver, the same binding over a store, a blob store and the
// formats alone, for a router built without the module. EVD-04 (#2772)
// adds CurrentDigests to it, the read of what a repository's paths hold
// now. EVD-03 (#2771) binds BuildSubjects (bind_build_subjects.go): the
// build service finds the run the caller may read, in the build section
// of its permissions, and EvidenceFiles reads its document
// (bind_build_subjects_test.go: TestAccBuildSubjects, on every store).
// LIFE-01 (#2780) adds File to the EvidenceFiles binding, the read of one
// evidence file's digest, size and properties by which the evidence module
// corrects its index after a file moved with its subject. EVD-06 (#2774)
// adds PutEntity to it, the one write outside the folder: the placeholder
// evidence about an entity is attached to; and BuildRepository to the
// BuildSubjects binding.
//
// DRIFT-03d (#2703) moved the root's rules into core: the caller authority,
// the remote reads' fences and the remote policy key to
// artifacts/core/remote, the project share rules and the in-process
// transport to artifacts/core/projectsource, the pull runtime and the
// native peer's absence rule to artifacts/core/pull, and the removal caller
// to artifacts/core/removal. The files that bind a contract are bind_*.go.
//
// # Testing
//
//   - TestUnitBundleQueries: the binding's items, a missing caller and the
//     settings' cap.
//   - TestUnitBundleSourcesFile: one file and a query's files as the
//     caller, with the repository's package type and class and the deploy
//     time; a missing file and an unreadable one alike, a repository that
//     cannot be a source, and a missing caller.
//   - TestUnitNew: a store is required, New calls none of its methods, the
//     API is bound and the keyring reaches the Terraform backend's settings.
//   - TestAccLogGC and TestAccRemoteWiringInstallsFormatHooks: the log of
//     each kind of garbage collection pass and the format hooks the remote
//     wiring installs.
//   - TestUnitPullRuntimeRefusesInvalidPeerBindings and
//     TestUnitPullPeerBindingWrapsOnlyARegistryReader: the pull peer binding
//     refuses a source it cannot open, for both kinds of storage reader,
//     and wraps only a registry type's reader in the native peer.
//   - TestUnitRegisterWorkStopsAtTheItemServiceError,
//     TestUnitOpenRemoteSourcesPolicyKeyFailures,
//     TestUnitOpenRemoteSourcesRefusesABadPrivateOrigin and the five
//     TestUnitRemote tests, over a store with one failing call: each error
//     path's error, a failed start that opens nothing and leaves the policy
//     key and its lease as they were, and the remote reads' fences refusing
//     a read that no longer stands and answering a statement the store
//     failed to run as the server's fault.
//   - TestUnitFederatedItems and TestUnitBundleItems: the two item-write
//     contracts over the module's item service and formats.
//   - release_bundle_repositories_test.go:
//     TestAccReleaseBundleRepositoriesEnsure and
//     TestAccReleaseBundleRepositoriesEnsureConcurrently, over the
//     in-memory store, SQLite and PostgreSQL: the storing repository
//     created once with its settings, an unknown project, a key another
//     kind of repository holds, a federated one used as it is, and first
//     calls that race; TestUnitEnsureAfterLosingTheCreate, the read a
//     caller makes after its create met the key.
//   - bind_evidence_files_test.go: TestAccEvidenceFilesTransaction, over
//     the in-memory store, SQLite and PostgreSQL, a failed transaction
//     leaving neither the file nor a blob reference and a second Put
//     conflicting; TestAccEntityPlaceholderTransaction, the same of an
//     entity's placeholder, which a second call finds;
//     TestUnitEvidenceFilesFeedAndEvents, a port write heard
//     by the item feed and by no event subscriber; and
//     TestAccEvidenceFilesLocate, a virtual repository's file found in its
//     local or federated member and refused in a remote's cache, and the
//     same file read under its lock.
//   - app's tests start the module through OpenRuntime, and the remote
//     suites under test/server/artifacts read remote content through it.
package artifacts
