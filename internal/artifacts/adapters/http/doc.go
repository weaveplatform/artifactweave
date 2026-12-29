// Package artifactshttp is the artifacts module's management REST: the
// ArtifactoryAPI partial of the artifactory spec's strict server (the
// repository, build, search, trash, storage summary and reindex
// operations) and the hand-written routes beside it (items, storage,
// trash, multipart uploads, transfer, the searches and AQL), with the item
// overlays and private paths of the formats whose files it serves, the
// package protocol list and the build actions' replay bindings. The router
// builds the partial from Deps with New and mounts its registrars in a
// fixed order.
//
// # Role
//
// artifacts module, HTTP adapter layer (management REST). The composition
// root mounts what this package exports beside the other partials. The
// package imports no server or router package: the router hands it what it
// needs as Deps. It embeds the item kit (itemkit), which the ecosystem
// partials share, and builds the ecosystem HTTP packages' protocols
// (Protocols). It reaches the access module only through access/api and the
// kernel's principal helpers, and the configuration module not at all: the
// descriptor's minimum redirect size reaches the kit as a function in its
// Deps.
//
// # Inputs
//
//   - Driving: the router, which embeds ArtifactoryAPI in the generated
//     strict server beside the other partials and the stubs, mounts the
//     registrars, SmartStatus and Protocols, installs HelmPartialReindex as
//     middleware, and hands KeyedBindings to the shared replay that wraps
//     the strict server's keyed operations.
//   - Deps, from the composition root: the metadata store, through Store,
//     which New gives the item kit too. It is the kit's store
//     (itemkit.Store) and the protocols' (pkgroute.Store); the handlers
//     read and write it and hand it
//     to the search, build, trash, garbage collection, repository and usage
//     code they call. Then the item kit's other dependencies (the blob
//     store, the remote sources, the work queue, the formats and their
//     settings, the access module's API, the redirect policy, the logger,
//     the overlays and the private predicate) and the handlers' own: the
//     remote connection pools, the remote status diagnostics, the garbage
//     collector, the multipart upload service, the blob mirrors and
//     location, the AQL and search limits, the releases module's
//     BundleReader for the AQL release domains, and the build, folder
//     download, Hugging Face and npm settings.
//   - The request's principal and decider in its context, which the
//     authentication middleware put there, and the raw query and body that
//     the router's request details keep for the operations that read them
//     (KeepsSearchQuery, KeepsRepositoryBody, KeepsBuildBody).
//
// # Outputs
//
//   - Store, the store Deps.Store holds. It names no access or
//     configuration-module store.
//   - ArtifactoryAPI, built by New: the strict operations of its slice of
//     the artifactory spec; the registrars RegisterItemRoutes,
//     RegisterTransferRoutes, RegisterStorageRoutes, RegisterTrashRoutes,
//     RegisterMultipartRoutes and RegisterSearchRoutes; SmartStatus;
//     HelmPartialReindex; and ProtocolOptions, the router kit's options for
//     every protocol.
//   - The router's contributions: KeyedBindings (the replay bindings of
//     build append, both build deletes and build promotion, which confirm a
//     committed action and answer for it),
//     SelfAuthenticated, SlashCollections, KeepsSearchQuery,
//     KeepsRepositoryBody, KeepsBuildBody, PrivateItem, and the overlays
//     TryCondaItem, TryMachineLearningItem and TryChefItem.
//   - Protocols: the package protocols with routers of their own.
//   - The configuration types AQLLimits, SearchLimits, Mirrors and
//     MirrorStatus, which the router's Config and the application name.
//
// # Invariants
//
//   - Registration order: the router mounts the item routes (with AQL)
//     first, then transfer, storage, trash, multipart and the searches, all
//     ahead of its hand-written stubs, so that each route claims the pattern
//     the spec derives and replaces its 501 stub rather than sitting beside
//     it (decision 0002). HelmPartialReindex is middleware that runs after
//     authentication and ahead of routing, which cannot match its path.
//   - Private paths are never served through the generic routes: the
//     overlays answer the paths PrivateItem names 404 on an item GET, a
//     checksum deploy never reuses their content, and trash and transfer
//     relocate or skip them by each format's own rule.
//   - Statuses, envelopes and error, log and metric text are what JFrog's
//     clients and the operators' logs read, so they stay byte-identical.
//   - A complete list written from store pages (decision 0043, "Streaming
//     complete lists"; #1409) answers the bytes it answered when it was
//     collected whole. The storage API's file list merges its trees' walks
//     in full path byte order, the order its uri sort gave, keeping the
//     first readable tree's item at each path; the dependency search names
//     each build once across its keyset pages; Get Repositories without
//     limit reads windows after the last key. Folder information walks its
//     trees' children in name order one tree after another, as it listed
//     them, and a folder's last-modified view folds the merged walk,
//     settling a tie as the collected read did. The trash can's views walk
//     its tree in path order (trash.Walk).
//
// # References
//
//   - Decision 0002:
//     docs/research/decisions/0002-spec-first-flat-crud-handwritten-item-paths.md
//     (hand-written item paths mounted ahead of the generated routes).
//   - Decision 0004: docs/research/decisions/0004-storage-sql-metadata-and-blobs.md
//     (the item model and content-addressed blobs).
//   - Decision 0010: docs/research/decisions/0010-retention-trash-and-gc.md
//     (the trash can and garbage collection).
//   - Decision 0012: docs/research/decisions/0012-search-and-aql.md (the
//     searches and AQL).
//   - Decision 0014: docs/research/decisions/0014-build-info.md (build-info).
//   - Decision 0029: docs/research/decisions/0029-cdn-delivery-and-download-redirect.md
//     (the download redirect).
//   - Decision 0043: docs/research/decisions/0043-api-reliability.md (retry
//     safety, idempotency keys and bounded execution).
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md
//     ("Dependency rules": a module reaches another only through its api).
//   - Target layout: docs/research/architecture-options/5-modular-monolith.md,
//     "Full package tree" (artifacts/adapters/http).
//   - https://github.com/weaveplatform/artifactweave/issues/1078 and
//     https://github.com/weaveplatform/artifactweave/issues/1090
//
// # Status
//
// RUN-05 (#2365) Generic deploys and multipart parts bypass the bounded-body deadline.
//
// RUN-02 (#2363) configures the metadata and multipart management routes' body limit.
// P18 OBS-04 records manual passes on either the runtime's collector or the
// adapter's own collector.
//
// Implemented P1 to P9c as the server root's management handlers; P9d made
// them the ArtifactoryAPI partial (WEB-08), moved them here (WEB-12) and
// narrowed their store to Store (ART-22). P10 gave a virtual repository's
// storage views 7.161.26's answers: the item info and properties of the
// first member's item the caller may read, 400 for the last modified and
// permissions views, and 404 for the statistics
// (https://github.com/weaveplatform/artifactweave/issues/1537).
// The GET searches' logic, the upstream search's included, is in
// artifacts/core/search; the upstream search's route and disclosure policy
// stays here. P15 RB-02 (#2082) moved the AQL find path (repository
// resolution, restrictions, scan factor, cap and read filter) to
// artifacts/core/search's AQLFind; searchAQL keeps the anonymous refusal,
// parsing, the actions, virtual repositories, nesting and rendering, and
// its answers did not change. P15 RB-08 (#2090) answers the releases and
// release_artifacts domains for an administrator over Deps.Releases
// (aql_releases.go), and binds an items query's criteria on them before
// the find; #2142 binds a builds or build.promotions query's criteria on
// the release rows its build paths' items reach the same way, before the
// build search. P17 HOOK-05 (#2260) runs the property workers
// (property_gate.go): the storage API's property edits and PATCH
// /api/metadata ask BEFORE_PROPERTY_CREATE per key set and
// BEFORE_PROPERTY_DELETE per key removed that an item holds, for the target
// and, recursively, every item below it, and AQL properties.update asks
// BEFORE_PROPERTY_CREATE per row's changed key, all before the edit's
// transaction; one STOP refuses the request with 409 and changes nothing.
// P23 SIG-05 (#2769) serves a repository's primary and secondary key pairs
// (repository_keypairs.go): the writes are updates of the repository's
// configuration that share UpdateRepositoryConfiguration's path, and the two
// downloads answer a public key to a reader of the repository.
// P17 HOOK-06 (#2261) asks the BEFORE_REPO_* workers before a repository
// create, update or delete, single or batched, and answers a refusal 403
// with the worker's message (repository_gate.go); internal/app's
// TestAccWorkersRepositoryOverStores runs them through the router.
// P17 HOOK-07 (#2262) gives the build service the gate, so a publish asks
// BEFORE_BUILD_INFO_SAVE, and UploadBuild answers a refusal 403 with the
// worker's message (builds.go); internal/app's
// TestAccWorkersBuildInfoOverStores runs it through the router.
// P23 EVD-02 (#2770) serves packagesSearch/leadFile over Deps.LeadFiles
// (lead_file.go), with one 404 for a package that is missing and one the
// caller may not read.
//
// # Testing
//
// The tests here call the partial and its helpers without the router, over
// in-memory stores and the access module of accesstest, which the package's
// test fixture binds as the router would: the storage summary and its
// formatting, the storage view's permissions, the streamed file list,
// folder information and last-modified view against the views collected
// whole, on the in-memory store, SQLite and PostgreSQL, and their store
// faults (storage_list_stream_test.go), the trash can's views likewise
// (trash_stream_test.go), the
// repository operations, the build actions' replay bindings and keyed
// appends, deletes and promotions through the shared replay, the
// transitive AQL peer rows and
// bounds, the AQL timeouts and the AQL release domains behind a router of
// the item routes alone, and
// the upstream search disclosures, and the property gates of a property
// edit and of AQL properties.update (property_gate_test.go), and the lead
// file operation's faults (lead_file_test.go). The route suites under
// test/server/artifacts reach the rest through the router.
package artifactshttp
