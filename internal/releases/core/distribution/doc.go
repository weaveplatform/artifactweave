// Package distribution distributes release bundles to edges: the
// Distribution service's system operations, a source's distribution and
// its trackers, and an edge's receipt of distributed versions.
//
// # Role
//
// releases module, core layer.
//
// # Inputs
//
// System reads and writes the call_home_enabled setting through the module
// store's settings, and takes the instance's identity from the module's Deps.
// Receiver takes a distribution stream's entries from the peer engine,
// the edge's trusted keys, and the artifacts module's BundleItems and
// Repositories. Distributor takes the signed versions in the module store,
// the edges federation/api's DistributionPeers lists, the
// DistributionTransport that carries each job, the source repositories'
// package types, and the edges' status entries as the StatusSink.
//
// # Outputs
//
//   - System: the Distribution version and service id (jfds@ over the
//     instance's UUID), a bounded probe of the metadata store whose failure
//     names the dependency alone, and the stored call_home_enabled.
//
//   - Authoriser: the destination check distribution and its deletion run
//     on the edges they selected, an administrator always and anyone else
//     through access/api's DestinationPermissions.Covers; ActionDistribute
//     and ActionDelete; TokenDescription, the mark of the tokens the
//     Distribution token operation issues.
//
//   - Receiver, releasesapi.DistributionApplier: stages a job's manifest
//     and artifacts by origin and stream, holding each artifact's content
//     against garbage collection (BundleItems.Hold), and once the complete
//     entry, the manifest and every artifact's content are in, enqueues a
//     ReceiveKind work item. Run completes it in a transaction of its own:
//     verifies the signature against the trusted keys, the manifest's
//     digest and every artifact against the manifest; creates missing
//     repositories when the manifest asks for it; places the artifacts with
//     the distribution marker; records the received version (Origin
//     received); and writes the receipt. A refusal rolls the placement
//     back and records Failed with its general and file errors. Either
//     outcome is appended to the stream as a status entry once a
//     DistributionTransport is bound. Expire fails a job whose stream the
//     federation kind found idle with GeneralLost, releasing its holds,
//     and Jobs lists every staged or finished job for its sweep (#2136).
//
//   - Distributor: Distribute selects the edge-role peers the rules match
//     and, unless a dry run, writes a tracker under a drawn 63-bit id with
//     one In queue job per edge at the last matching rule's priority
//     (model.TargetPriority, #2157), opens each job's
//     stream high priority first and appends the manifest, the artifacts
//     and complete, in one transaction. Received, the StatusSink, records
//     an edge's Completed or Failed once per job and settles the tracker.
//     Abort cancels the version's active jobs and records them aborted.
//     Delete, a remote delete (DIST-06), selects the edges the rules
//     select, or without rules those holding a completed distribution of
//     the version [I], refuses while a distribution of the version to one
//     of them is active [I], and writes a delete tracker whose jobs' streams
//     carry a delete entry and complete; with on_success delete, the last
//     job's Completed queues a RemoveSourceKind work item, whose run
//     (RunRemoveSource) deletes the version through RemoveSource, the
//     version delete path, leaving a version that path refuses.
//     Trackers and Tracker read the TrackerViews the status reads answer,
//     a queued job In progress once its first entry is acknowledged, and
//     a version read answers 404 once the version is gone; EdgeNodes lists
//     the edges, this instance first when asked.
//
//   - Distributor's dynamic distribution and maintenance (DIST-07):
//     Dynamic selects the edges, draws the tracker id, creates and signs
//     the version dynamic-<tracker>/1 [I] through CreateSigned and
//     distributes it under that id, removing it again should the
//     distribution fail to start. StuckDistributions lists the trackers
//     with a job queued StuckAfter or longer with nothing acknowledged
//     [I], and at once those with a job whose stream diverged from its
//     edge [I] (DistributionTransport.Diverged, DIST-RESET-01). IssueToken
//     issues a single-use, three-minute token for one action, storing only
//     its SHA-256; Unlock (UNLOCK_STUCK) and StopAll (STOP_ALL) redeem it
//     in the transaction that fails the stuck jobs with "Unlocked by
//     maintenance" [I], cancelling their streams, or a diverged job alone
//     with "Distribution stream diverged" [I], forgetting its stream
//     (DistributionTransport.Abandon), or aborts every job that is not
//     final, cancelling their streams or forgetting a diverged one, unless
//     a dry run.
//     RedistributeLastDays distributes to one edge each version
//     distributed and completed somewhere in a window of up to seven UTC
//     days [I].
//
//   - Receiver's remote delete: a delete entry and complete stage a job
//     that the ReceiveKind work item completes by removing the received
//     version's files through BundleItems.Delete, keeping each one another
//     received version lists [I] (BundleStore.SharedPaths), then the
//     folders those removals left empty (BundleItems.PruneFolder), and its
//     record; a version the edge does not hold completes without change.
//
//   - Receiver.CheckImport and PlaceImport: an imported archive's version
//     through the same verification and placing as a received one, with
//     content the importer already wrote, never creating a repository;
//     a refusal is an ImportRefusal with the message a receipt's general
//     and file errors would carry.
//
//   - PrepareClone: the module's clone hook, in the caller's transaction.
//     Each source job that is not final ends Failed with
//     releasesapi.GeneralCloned through Distributor.Received over a
//     transport that sends nothing, and each received job the edge had not
//     finished is discarded through Receiver.Discard; finished trackers,
//     receipts and bundles stay as history.
//
// The completion runs as a work item, not inside Apply: the stores have no
// savepoints, and a failed statement aborts a PostgreSQL transaction, so a
// refused placement inside the engine's transaction would stop the stream
// rather than report Failed.
//
// Tracker ids are drawn from crypto/rand, not counted: an edge names a job's
// stream distribution:<tracker>:<edge> and refuses a second source's stream
// of the same name, so two sources counting from 1 would collide on their
// first job. FriendlyID numbers a version's trackers from 1 for people.
//
// Events (events.go, DIST-08): the source stages a tracker's
// distribute_started or delete_started where it creates it (with each
// delete job's destination delete_started), each job's destination event
// where it becomes final, and the tracker's final distribution event in
// settle, which sets its finish time once; the edge stages
// artifactory_release_bundle events where it stages a delete entry and in
// finish. Each joins the transaction of its write, so a redelivered entry
// or status, which writes nothing, stages nothing.
//
// # References
//
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Full package
//     tree".
//   - Plan:
//     docs/implementation/plan.md#p15-release-bundles-v1-and-distribution.
//   - Context map: the releases row, restated in the module root's doc.go;
//     https://github.com/weaveplatform/artifactweave/issues/958 holds the
//     map.
//   - Decision 0023:
//     docs/research/decisions/0023-release-bundles-and-distribution.md.
//   - Decision 0021:
//     docs/research/decisions/0021-peer-trust-and-sync-protocol.md.
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md.
//
// # Status
//
// The abort proof verifies the public tracker reports the aborted result
// before and after the terminal edge status arrives (#2477).
//
// P15: the system operations (RB-01), the destination Authoriser (RB-09,
// #2091), the edge's receiver (DIST-03, #2095) and distribution with its
// trackers, abort and status (DIST-05, #2099), remote delete from the
// edges (DIST-06, #2100), the placing of imported versions (RB-07,
// #2098), dynamic distribution and the maintenance operations
// (DIST-07, #2101), the distribution, destination and
// artifactory_release_bundle events (DIST-08, #2102), the expiry of a lost
// job's staging (#2136) and the last matching rule's priority (#2157).
// P18 records an accepted Distribution request after its tracker commits.
// P37: UNLOCK_STUCK ends a job whose stream diverged after a restore
// (DIST-RESET-01, #2414).
// P37 CLONE-01 (#2395): PrepareClone, with its transport, moved here from
// the module root (DRIFT-03e). clone_test.go: TestAccPrepareClone,
// TestAccPrepareCloneFails and TestUnitClonedTransport.
package distribution
