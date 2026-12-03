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
//   - Authoriser: the destination check distribution and its deletion run
//     on the edges they selected, an administrator always and anyone else
//     through access/api's DestinationPermissions.Covers; ActionDistribute
//     and ActionDelete; TokenDescription, the mark of the tokens the
//     Distribution token operation issues.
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
//     DistributionTransport is bound.
//   - Distributor: Distribute selects the edge-role peers the rules match
//     and, unless a dry run, writes a tracker under a drawn 63-bit id with
//     one In queue job per edge at its rule's priority, opens each job's
//     stream high priority first and appends the manifest, the artifacts
//     and complete, in one transaction. Received, the StatusSink, records
//     an edge's Completed or Failed once per job and settles the tracker.
//     Abort cancels the version's active jobs and records them aborted.
//     Trackers and Tracker read the TrackerViews the status reads answer,
//     a queued job In progress once its manifest is acknowledged;
//     EdgeNodes lists the edges, this instance first when asked.
//   - Receiver.CheckImport and PlaceImport: an imported archive's version
//     through the same verification and placing as a received one, with
//     content the importer already wrote, never creating a repository;
//     a refusal is an ImportRefusal with the message a receipt's general
//     and file errors would carry.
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
// # References
//
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Full package
//     tree", line 351.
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
// P15: the system operations (RB-01), the destination Authoriser (RB-09,
// #2091), the edge's receiver (DIST-03, #2095) and distribution with its
// trackers, abort and status (DIST-05, #2099), and the placing of
// imported versions (RB-07, #2098). Deletion from edges is
// DIST-06's.
package distribution
