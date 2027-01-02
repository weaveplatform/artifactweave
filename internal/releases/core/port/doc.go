// Package port declares the releases module's store ports: the bundle
// store, the distribution store, the four release bundle v2 stores and
// Store, the part of the metadata store the module uses.
//
// # Role
//
// releases module, core layer, store ports. The module's adapters implement
// BundleStore, DistributionStore and Store: adapters/sql over the shared SQL
// unit of work and adapters/inmem over a shared memtx.Store, both held to the
// contract in adapters/storetest. The ports take and return the module's
// core/model values and kernel.Page, and join the unit of work of
// platform/tx.
//
// # Inputs
//
//   - Release bundle versions with their artifacts, keep marks, retention
//     audits and exports, and distribution trackers with their jobs, to
//     store; names, versions, ids and peers to look up; a BundleFilter with
//     a BundlePage (an offset and a limit), or job statuses, to narrow a
//     listing.
//   - The context of the caller's transaction, which every call joins.
//
// # Outputs
//
//   - BundleStore: Create, Get, Update, ReplaceArtifacts, Delete, List
//     (newest first, with whether more follow), Latest, Artifacts and
//     SharedPaths (a version's target paths another version of an origin
//     also lists); SetKeep, Kept, AddAudit and AuditPage;
//     RetentionConfig, PutRetentionConfig and Candidates; PutExport, Export and
//     DeleteExport.
//   - DistributionStore: CreateTracker (a caller-drawn or assigned ID and
//     the version's next FriendlyID), Tracker, UpdateTracker and Trackers;
//     PutJob, Jobs, JobsForPeer and JobByStream.
//   - BundleFilter and BundlePage.
//   - AuditQuery and CandidateQuery with their Normalize, and
//     SelectCandidates, MatchPattern and FoldASCII: retention's two rules,
//     their union, the report's pattern and orders as pure functions, the
//     contract the SQL query implements and the in-memory store runs.
//   - ReceiveStore: an edge's staged distribution jobs (Staged, PutStaged,
//     StageArtifact, StagedArtifacts, WaitingOn, ClearStaging) and their
//     receipts (Receipt, PutReceipt, DeleteReceipt), keyed by origin and
//     stream.
//   - The release bundle v2 stores (lifecycle.go, decision 0046):
//     VersionStore (LockName, Create, Get, GetForUpdate, Update, Delete,
//     List and Names), VersionFileStore (Add, Replace, List, ListByPath and
//     Containing),
//     PromotionStore (Create, Get, Update, Delete, List, Latest, AddFiles,
//     Files, Protecting, At, ProtectingBelow, DropFiles, DropMoved,
//     MarkMoved, MarkOverwritten and
//     ByStage) and DeletedVersionStore (Put, Get, List
//     and Remove); Window, VersionQuery and PromotionQuery with their
//     Normalize, DeletedOrder and the Order names. A list returns one
//     window and the whole list's total.
//   - Store: tx.Runner, Bundles, Distribution, Received, Versions,
//     VersionFiles, Promotions and DeletedVersions, and the platform's
//     Instance and Events, the module event stream the module's events are
//     staged on (DIST-08).
//
// # Invariants
//
//   - Errors are the kernel's sentinels, wrapped: kernel.ErrNotFound for a
//     missing bundle or tracker, kernel.ErrConflict for a bundle version
//     that exists, two artifacts with one target path, two jobs for one
//     peer, or an artifact list changed after signing.
//   - A bundle version's artifact list is frozen once it is signed
//     (model.BundleState.Editable).
//   - Retention audits outlive the bundle versions they record: Delete keeps
//     them, and AddAudit takes a bundle that no longer exists.
//   - A release bundle v2 time has millisecond precision, and a promotion
//     is addressed by its version and its creation time to the millisecond.
//     Deleting a version removes its files, promotions and promoted files;
//     deleting a promotion removes its promoted files and leaves the
//     version, whose current stage, promotion time and release status no
//     store derives. A window without a positive limit, an unknown order
//     and a query without its required fields are kernel.ErrInvalid.
//   - No v2 store checks a permission; core/authority does.
//
// # References
//
//   - Decision 0023: docs/research/decisions/0023-release-bundles-and-distribution.md.
//   - Decision 0046: docs/research/decisions/0046-release-bundles-v2-and-lifecycle.md.
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md
//     ("Persistence" and "Names the migration introduces", which lists
//     Store).
//   - Research 15: docs/research/15-data-model.md, lines 709 to 714 (the
//     bundle and distribution tables) and line 760 (bundle retention as
//     built).
//   - Target layout: docs/research/architecture-options/5-modular-monolith.md,
//     "Full package tree" (a storage skeleton holds core/port/store.go and its
//     store adapters), "Full package tree" (the releases module's core/port),
//     "Storage and persistence" (each module owns its store ports) and
//     "Package mapping" (the metadata store split into each module's
//     core/port/store.go).
//   - Plan: docs/implementation/plan.md#p2-stores, task 1,
//     #p15-release-bundles-v1-and-distribution and
//     #p9d-modular-monolith-migration, epic STO
//     (https://github.com/weaveplatform/artifactweave/issues/939).
//   - https://github.com/weaveplatform/artifactweave/issues/1053
//
// # Status
//
// Implemented P2: BundleStore and DistributionStore, with the metadata
// store's in-memory, SQLite and PostgreSQL stores (pull request 3). Moved
// here in P9d, where Store is declared. P15: List pages by offset
// newest first and Latest answers a name's newest version, for the
// version operations (RB-03); ReceiveStore holds what an edge receives
// (DIST-03, #2095). P24: the release bundle v2 stores (FND-02,
// #2834). RB-04 (#2842): VersionQuery filters by tags, release statuses,
// a prefix and a predicate of the caller and orders by semantic version;
// VersionStore.Groups and GroupQuery list the names with their latest
// version; VersionFileStore.Containing takes a path alone. GQL-01 (#2859):
// VersionFileStore.ListByPath.
//
// # Testing
//
//   - releases_test.go: TestUnitBundlePageNormalize.
//   - lifecycle_test.go: TestUnitLifecycleQueries (Window.Check, the two
//     queries' Normalize and DeletedOrder).
//   - lifecycle_query_test.go: TestUnitMatchTag, TestUnitSortSemver and
//     TestUnitGroupQuery.
//
// The ports themselves run in the contract suite (adapters/storetest): the
// metadata store's Bundles, BundleRetention, BundleExports, Distribution,
// Staging, StagedArtifacts, Receipts and Lifecycle subtests run them on its
// in-memory, SQLite and PostgreSQL stores, and compile-time assertions in
// the in-memory and SQL stores' tests show that both satisfy Store.
// P18 adds a transaction-scoped name fence and a local source-version
// existence check for the first-bundle counter.
package port
