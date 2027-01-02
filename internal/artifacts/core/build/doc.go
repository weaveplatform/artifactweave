// Package build implements the Builds API (decision 0014): publishing,
// reading, appending to, renaming, promoting and deleting build-info runs,
// discarding old ones, and finding the items a run's artifacts are.
//
// # Role
//
// artifacts module, core layer: the build-info service. A run is a store
// record and a document item in its project's build-info repository, and
// every change writes both through the item service (artifacts/core/item) in
// one transaction. As artifacts core, it never imports the module's adapters
// or an ecosystem http package (decision 0044, dependency rule 8).
//
// # Inputs
//
//   - Driving: the Builds API handlers, the keyed append's, delete's and
//     promotion's handlers and replay bindings (AppendKeyed, DeleteKeyed,
//     PromoteKeyed and their Confirm functions, which the shared replay in
//     platform/idempotency runs in its transaction), the build
//     searches, and the request limits, which find a build's repository
//     through ProjectKey.
//   - Driven: the metadata store, through Store (the item service's store,
//     item.Store, with build runs, their promotions and the keyed actions'
//     reports), the blob store
//     (platform/blob.Store) that holds each run's document, and the item
//     service with the format registry (Formats) and the work queue (Work),
//     so a document item runs its format's hooks as any write does.
//   - Build-info documents as the JFrog CLI and the build tools send them
//     (Parse), and the access check the caller passes for what a run may
//     reach (Access).
//   - The registered before-action gate (Gate, artifacts/api.Gate), which
//     Publish asks BEFORE_BUILD_INFO_SAVE (gate.go).
//
// # Outputs
//
//   - Published, appended, renamed, promoted and deleted runs (Published,
//     Append, Promotion and PromotionResult, Delete), a keyed append's run
//     ID and its confirmation (AppendKeyed, ConfirmAppend), a keyed delete's
//     or promotion's report ID and the runs or messages it reported
//     (DeleteKeyed, ConfirmDelete, PromoteKeyed, ConfirmPromote), and runs
//     discarded under a retention setting (RetentionSettings, Discard).
//   - Runs, names and numbers read back, and the items a run's artifacts
//     are (Artifacts, SearchArtifacts, Find). NamePages and RunPages walk
//     the names and numbers a page at a time for a list written as it is
//     read, and NoRuns is the error of a build that showed the caller no
//     numbers.
//   - DocumentOf (subject.go): the repository and path of the stored
//     document of one run, by number and an optional start time in
//     seconds or milliseconds, the latest the caller may read. Evidence
//     about a build is attached to that file.
//   - The started-time form JFrog writes (StartedLayout, FormatStarted,
//     ParseStarted), LATEST (Latest) and a run's project (ProjectKey).
//   - Errors: ErrInvalid, ErrNoTarget and the store's sentinels.
//
// # Invariants
//
// P11 EVT-02 records uploaded/deleted runs and successful non-dry promotions
// through artifacts/api typed facts, in the owning transaction. Facts retain
// run identity and sanitized actor context without copying build documents.
//
//   - A run's record and its document item change together or not at all,
//     so the Builds API, the storage API and AQL agree (decision 0014).
//   - A document whose module lists one file twice is refused unless the
//     service allows it, which a server does by default
//     (build.block_duplicate_entries).
//   - Error texts reach clients and stay byte-identical.
//   - A run's artifacts and dependencies are never files of a repository's
//     evidence folder, though one holds the same bytes and build
//     properties: promotion and the delete of a run's artifacts leave the
//     folder alone (P23 FND-03, #2763).
//   - A keyed delete's or promotion's report commits with its effect and
//     outlives its receipt, so a replay always finds what the action
//     reported; a dry run or an aborted promotion stores none.
//
// # References
//
//   - Decision 0014: docs/research/decisions/0014-build-info.md.
//   - Research 22: docs/research/22-aql-searches-build-info.md, section 3.
//   - Decision 0032: docs/research/decisions/0032-package-format-handlers.md
//     (every write reaches a format through the item service).
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md,
//     "Dependency rules".
//   - Target layout: docs/research/architecture-options/5-modular-monolith.md,
//     "Full package tree" (core/build), "Package mapping" (the mapping row)
//     and rule 2 in "Summary".
//   - Plan: docs/implementation/plan.md#p5-full-aql-searches-build-info and
//     #p9d-modular-monolith-migration, epic ART
//     (https://github.com/weaveplatform/artifactweave/issues/941).
//   - https://github.com/weaveplatform/artifactweave/issues/1011,
//     https://github.com/weaveplatform/artifactweave/issues/1088 and
//     https://github.com/weaveplatform/artifactweave/issues/1410
//
// # Status
//
// Implemented P5 to P9c: the Builds API, promotion and retention in P5, and
// the idempotent append replay after it. Moved here in P9d. IDEM-01 (#1406)
// moved the receipt work to the replay keyed operations share
// (platform/idempotency), leaving the append's effect and reload here.
// IDEM-02 (#1410) added the keyed delete and promotion, with their reports.
// HOOK-07 (#2262) added BEFORE_BUILD_INFO_SAVE: Publish asks the gate once
// the document is parsed and the caller authorised, before its transaction,
// with JFrog's DetailedBuildRun of the document (artifacts/api
// BuildInfoPayload). A STOP stores nothing, a WARN publishes with the
// warning header. Only a publish is a save: Append, rename, promotion,
// deletion and retention ask nothing [I]. The document item's write stays a
// server write (WithServerWrite), so it asks no BEFORE_UPLOAD or
// BEFORE_CREATE. P23 EVD-03 (#2771) added DocumentOf. P24 RB-03 (#2841)
// added BundleFiles and BundleRun (bundle.go): a run's files as a promotion
// finds them, with the entries found as no file named, for a release
// bundle v2 made from the build (TestUnitBundleFiles, TestUnitBundleRun).
//
// # Testing
//
//   - build_test.go, duplicates_test.go and promote_test.go: publishing,
//     reading, appending, renaming, deleting and promoting runs.
//   - retention_test.go: discarding runs under a retention setting.
//   - replay_test.go: the keyed append's, delete's and promotion's effects
//     and reloads under the shared replay: bound to the run or report they
//     first committed, refused once access is revoked or the run is renamed
//     or deleted, rolled back with their receipt, and pruning expired
//     reports.
//   - format_test.go and sidecar_test.go: the document item through the
//     format hooks, and its checksum sidecars.
//   - fault_test.go: every store failure surfaces and changes nothing.
//   - subject_test.go: TestUnitDocumentOf, the run a number and a start
//     time name, a run the caller may not read passed over, a start time
//     that is not digits, and a store failure.
//   - evidence_test.go: TestUnitBuildSkipsEvidence, a run whose artifact
//     and dependency have copies in the evidence folder listed, promoted
//     and deleted without them, and a document naming an evidence path
//     promoting nothing.
//   - gate_test.go: BEFORE_BUILD_INFO_SAVE with a fake gate: after
//     authorization and validation, a STOP stores nothing for a new or a
//     replaced run, WARN, no payload when no worker wants it, the payload,
//     the server-write marker, and no gate inside a transaction.
package build
