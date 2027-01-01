// Package item writes and removes artifact items: deploy, checksum deploy,
// folders, client checksums and sidecars, delete into the trash can, copy,
// move, archive explode, the remote cache and zap, and the derived work the
// formats queue.
//
// # Role
//
// artifacts module, core layer. The deploy flow of decision 0004 and every
// other write of an item run here, and every write reaches the repository's
// format through its hooks (decision 0032). The target layout publishes this
// service to other modules as artifacts/api.Items, which P9d does not create:
// no other module calls it today, and artifacts/api's Status names it. As
// artifacts core, it never imports the module's adapters or an ecosystem http
// package (decision 0044, dependency rule 8); of the format slices it imports
// only the generic one, the handler a nil format registry falls back to.
//
// # Inputs
//
//   - Driving: the artifacts HTTP handlers and the format protocol packages
//     (deploy, checksum deploy, folders, delete, copy and move, explode,
//     sidecars, restore); remote retrieval, which stores upstream content in
//     a remote repository's cache (Cache) and zaps it (Zap); the build,
//     registry and Terraform state services; and the composition root, which
//     registers the formats' derived work and the remote cache cleanup with
//     the work queue (RegisterWork, RegisterCacheMaintenance).
//   - Driven: the metadata store, through Store: what the formats see
//     (format.Store: repositories, items, the package index, the remote
//     cache and transactions), with the blob references, the trash can, the
//     settings and configuration documents, the work queue and the lease
//     table, which the registry and build services' stores embed; the blob
//     store (platform/blob.Store); the format registry (core/format.Registry;
//     nil means the generic handler for every type); the access module's
//     Keys, which derived work signs metadata with; and the work queue that
//     takes derived work (Enqueuer).
//
// # Outputs
//
//   - Items and their blob references, written in one transaction, with the
//     format's hooks run inside it and the package index kept in step
//     (core/pkgindex).
//   - Deleted content moved to the trash can while it is on, and restored
//     from it (Restore); purged content's blob references released.
//   - Copy and move results (TransferResult), explode results, and the
//     remote cache's entries and zap counts.
//   - Release bundle content placed by SHA-256 and removed (PutBundle,
//     DeleteBundle and DeleteBundleFolder with BundlePut) under the
//     bundle-write marker, through the checksum deploy and the client
//     delete paths, so the hooks, the item feed and the events see an
//     ordinary local change. HoldBundle and ReleaseBundle take and drop a
//     blob index reference on staged content, indexing content the blob
//     store holds but the index does not.
//   - Derived work queued on the persistent work queue (decision 0033), and
//     its runs: reindexes (Reindex, ReindexPath) and the remote cache
//     cleanup (KindCacheCleanupSchedule, KindCacheCleanup) and renewal
//     (KindCacheRenewal, and KindCacheLeaving for a remote given a URL, with
//     QueueCacheLeaving for that update, and CacheHolds, LeftCacheOwes,
//     QueueCacheRenewal and AwaitCacheRenewal for the readers that meet a
//     cache that owes one).
//   - Errors the HTTP layer maps onto statuses: ErrChecksumMismatch,
//     ErrBadChecksum, ErrNoBlob, ErrConflict, ErrCollected, ErrBadArchive,
//     ErrOverwriteDenied with OverwriteDeniedError (and ArtifactNotFound,
//     the text that hides it), and SidecarError.
//   - StorageFault, with MarkStorageFault: a failure of the server's own
//     storage while the cache keeps a remote file: a failed open or read
//     of its copy by the format's Validate hook, its inspection or a
//     publication hook, a failed write or commit of the copy or of its
//     spool file, or a failed call of the store that publishes it (the
//     store's verdicts, not found, conflict and invalid, excepted). It is
//     format.ErrStorageFault, a server fault, not the upstream's; a failed
//     read of the upstream's body stays the upstream's
//     (https://github.com/weaveplatform/artifactweave/issues/1269). So is a
//     format hook's failure (guard, Admit, Deployed, Annotated) while the
//     cache keeps a file when a statement the store failed to run lies
//     under it (kernel.ErrStore); a hook's refusal keeps its error
//     (https://github.com/weaveplatform/artifactweave/issues/1470).
//
// # Invariants
//
// P11 EVT-02 records deployed/cached/deleted item facts, ordered transfer facts
// and normalized property deltas in the same metadata transaction. Raw cache,
// derived files, restore and maintenance deletion use those service boundaries.
// Append failure rolls back metadata; blob bytes left unreferenced remain GC work.
// A selected background cache fill may also supply a local FinalFence. It runs
// after every item/index/property/cache/event effect and before commit, so a
// failed worker-ownership check rolls all metadata effects back together.
//
//   - Content is written to the blob store before the transaction opens, so
//     no blob write holds the write lock; the item and its blob reference
//     then commit together or not at all.
//   - The cache of a project-scoped remote holds files of one source. The
//     first file binds an empty cache to what CacheOrigin names, a file of
//     another source is refused while the cache holds anything, and the
//     renewal empties it in batches and binds it anew with the last of them
//     (cache_renewal.go, #1771).
//   - Every write runs the repository's format hooks inside its transaction,
//     so a format indexes what it deploys and a delete prunes the package
//     index for every format.
//   - Work kind strings and the JSON written to work items are persisted, so
//     they never change; error and refusal texts reach clients and stay
//     byte-identical, Artifactory's where JFrog documents one.
//
// # References
//
//   - Decision 0004: docs/research/decisions/0004-storage-sql-metadata-and-blobs.md
//     (the deploy flow, items and content-addressed blobs).
//   - Decision 0010: docs/research/decisions/0010-retention-trash-and-gc.md
//     (the trash can).
//   - Decision 0032: docs/research/decisions/0032-package-format-handlers.md
//     (every write reaches a format through the item service).
//   - Decision 0033: docs/research/decisions/0033-persistent-work-queue.md
//     (derived work and cache maintenance kinds).
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md,
//     "Public types and published api surface" and "Dependency rules".
//   - Research 24: docs/research/24-package-format-handlers.md.
//   - Target layout: docs/research/architecture-options/5-modular-monolith.md,
//     "Full package tree" (core/item), the deploy write path in "Deploy write
//     path", "Package mapping" (the mapping row) and rule 2 in "Summary".
//   - Plan: docs/implementation/plan.md#p3-repositories-generic-artifacts-cli-aql-shape
//     to #p9-remote-repositories, and #p9d-modular-monolith-migration, epic
//     ART (https://github.com/weaveplatform/artifactweave/issues/941).
//   - https://github.com/weaveplatform/artifactweave/issues/1010 and
//     https://github.com/weaveplatform/artifactweave/issues/1088
//
// # Status
//
// P24 PRO-02 (#2846): protection of promoted files (protection.go). With
// Service.Protector set, a deploy, a checksum deploy, an exploded entry, a
// trash or archive restore, a delete and a copy or move ask in their own
// transaction, after the permission, whether a promotion holds the file
// they would replace or remove, and are refused with a 409
// format.RejectionError that wraps *artifactsapi.ProtectedError. Files a
// format derives, remote caches and changes from a federation member are
// not asked about. protection_test.go: one test per kind of operation.
//
// P23 LIFE-02 (#2784): evidence in a federated repository (federated.go).
// The feed and ListFederated leave evidence.verdict out, and a change to it
// alone is not fed. ApplyFederated and DeleteFederated on an evidence path
// keep this member's verdict, run no format hook and publish
// evidence_file.changed in place of the artifact and property events.
// feedRemoved sends subjects before evidence, and a move its new files
// before its removed ones; a removal says whether the evidence stayed
// (ItemChange.KeepEvidence), which DeleteFederated repeats and
// DiscardFederated always does. federated_evidence_test.go:
// TestUnitMemberEvidenceVerdict, TestUnitMemberEvidenceRemoval,
// TestUnitMemberEvidenceFaults and TestUnitEvidenceFeedOrder.
//
// Implemented P3 to P9c. Moved here in P9d. P11 adds typed durable producers
// (events.go). P17 HOOK-03 (#2258) adds the write gates (gate.go): with
// Service.Gate set, Deploy, Upload, DeployByChecksum and Explode ask
// BEFORE_UPLOAD before any content is streamed, and DeployCommitted,
// DeployByChecksum, MakeFolder (each folder it creates, parents first) and
// Explode (each entry, in its validation pass) ask BEFORE_CREATE before the
// metadata transaction. GateCreate and GateUpload serve callers that write
// in their own transaction, which mark it WithCreatesGated; a gate asked
// inside a transaction is ErrGateInTransaction. Server writes, bundle
// writes, federated applies and cache fills ask nothing. P17 HOOK-04
// (#2259) adds the copy, move and delete gates (gate_transfer.go): Copy and
// Move ask BEFORE_COPY or BEFORE_MOVE per planned item, matched on the
// source, a STOP failing that item's plan and a dry run asking nothing;
// Delete asks BEFORE_DELETE of its target and each file below before its
// transaction, the first STOP refusing it all. GatesDelete and GateDelete
// serve callers that delete in their own transaction, which mark it
// WithGatesSettled. System deletions (trash, cleanup, cache maintenance, a
// move's source removal) run as server writes and ask nothing. P17 HOOK-05
// (#2260) adds the property gates (gate_property.go): GatesAnnotate and
// GateAnnotate ask BEFORE_PROPERTY_CREATE per key set and
// BEFORE_PROPERTY_DELETE per key removed that the item holds, for the
// property APIs to call before their transaction; Annotate itself asks
// nothing, so a property change inside another action is not gated. P15 RB-04 adds PutBundle and
// DeleteBundle (bundle.go), the writes behind artifacts/api.BundleItems;
// RB-06 (#2089) adds DeleteBundleFolder for a source version's folder;
// DIST-03 (#2095) adds HoldBundle and ReleaseBundle.
// P15 DIST-02 (#2094) adds EdgeGate (edge.go): on an edge a client's write
// into a local or federated repository other than artifactory-edge-uploads
// is a 403.
// P24 FND-03 (#2835) adds the release bundle v2 storing repositories
// (storing.go): the 400s captured from 7.x against release-bundles-v2,
// which the releasebundles format and Transfer answer with, and
// StoringGate, which refuses a client's delete there before any item is
// read, so a folder that holds no file is refused too. EdgeGate exempts
// them, as it exempts release-bundles.
// P23 FND-03 (#2763) reserves the folder .evidence at the root of a local or
// federated repository (evidence.go), and LIFE-01b (#2783) at the root of
// a remote repository's cache. EvidenceGate refuses a client's write
// to it with 7.x's 403, asked wherever EdgeGate is and again of every path a
// write chooses for itself: an archive's entries, a transfer's planned
// destinations, the path a format admits, a worker's modifiedRepoPath, a
// trash restore's destinations and an archive restore's records. A
// federated member's change passes; a release bundle write does not. A
// client's delete, copy, move or recursive property change of a whole
// repository passes the folder over, and Resolve returns its paths without
// asking the format. PutEvidence, OpenEvidence, SetEvidenceProperties and
// DeleteEvidence are the writes behind artifacts/api.EvidenceFiles: no
// hook, gate, event or trash can, and a report to the item feed.
// EvidenceSubject and LocateEvidenceSubject find the file evidence is about.
// EVD-01 (#2767) adds LockEvidenceSubject, which reads it under its row
// lock so a create decides by the content that is there when it commits.
// EVD-04 (#2772) adds CurrentEvidenceDigests, the SHA-256 of the file at
// each of a repository's paths, by which a read hides evidence of
// overwritten content.
// NAT-01 (#2775) adds DeployWithCompanion (companion.go), which stores a
// published file and its companion in one transaction.
// PutEntity (EVD-06, #2774) stores the placeholder evidence about an entity
// is attached to, below .entities, an ordinary folder.
// P23 LIFE-01 (#2780) makes a file's evidence its companion
// (evidence_lifecycle.go): the files below .evidence/<SHA-256 of the
// file's path>. A delete trashes or removes them with the file, under the
// file's own trash time and caller; a copy writes those about the content
// copied at the target's folder, and a move takes them all and leaves the
// source's folder empty; RestoreEvidence is the trash can's way back. Each
// runs in the file's transaction, asks no gate, hook or right of its own,
// is in no count the operation reports, and publishes
// artifacts/api.EvidenceFileChanged in place of any artifact or property
// event (events.go, core/events). A repository whose root has no .evidence
// folder pays one read and nothing else. A copy or move that names a path
// below .evidence as its source is refused as a write there is. A
// different file already at a companion's target is ErrConflict, and the
// whole operation rolls back: evidence is never replaced.
// P23 LIFE-01a (#2781) makes that evidence part of the file's archive unit
// (archive_evidence.go). The mover lists it once the unit's files are
// locked, stages it with them, stores its records under the files'
// execution and times with no package version, and removes it one file at
// a time, into the trash can when the files go there. The restorer finds
// those records by execution and original evidence folder, verifies their
// content, and writes them below the folder of the path the file returns
// to, after the file and before the hot references are taken. Evidence is
// in neither's result, limit, rights, gates or format hooks, no selection
// names its records, and an evidence file is refused as a unit of its own.
// P23 LIFE-01c (#2782) adds three rules. Target.KeepEvidence makes a
// removal one half of an overwrite: a delete, a purge and a move's source
// that set it leave the evidence where it is, and the move gives what it
// moved a copy of the evidence of its content (the registry's push to an
// existing tag, with and without Tag Retention; ShareEvidence copies it
// to a retained version that was not moved). A delete or a move of a
// folder takes the evidence that names a path at or below the folder
// though no file is there (removeEvidenceBelow, moveEvidenceBelow), found
// by ItemStore.PropertyValuesBelow on the evidence files' subject property
// and only in a repository that has an evidence folder; a move takes it
// only when the whole folder went. And underive removes a file's evidence
// with the file, for good.
// P23 LIFE-01b (#2783) reserves the folder in a remote repository's cache
// too (ReservesEvidence), and the port's reads and writes take the cache
// as a remote repository's files. What the cache removes on its own keeps
// the evidence (KeepEvidence): the unused clean-up, which also passes the
// folder's files over since by age they are always unused, removeFiles
// and underive on a cached file, and a refetch, which is an overwrite.
// A client's delete removes it as in a local repository, with no trash
// can; and a delete of a cache path that holds no item still removes the
// evidence that names it or a path below it (removeEvidenceAt), because
// an evicted file's path is the only name its evidence has left.
//
// # Testing
//
//   - item_test.go, format_test.go, admit_test.go and overwrite_test.go:
//     deploys, checksums and the format hooks around every write.
//   - companion_test.go: a file and its companion stored together or not at
//     all.
//   - transfer*_test.go, archive_test.go and sidecar_test.go: copy and move,
//     explode and checksum sidecars.
//   - storing_test.go: the storing gate's refusal and what passes it, and
//     the transfer text with a v2 storing repository on either side.
//   - cache_test.go, cache_check_test.go, cache_fault_test.go,
//     cache_hook_test.go, cache_maintenance_test.go, smart_test.go and
//     restore_test.go: the remote cache, a failed read of its copy under
//     check, a failed write or store call while it keeps one, a statement
//     the store failed to run under a hook, its cleanup, smart remote
//     properties, restore and zap. cache_restart_test.go's TestAcc tests run
//     the cleanup over SQLite across a restart and a concurrent download.
//     cache_renewal_test.go: a cache is of one source, over a renewal of
//     several runs, upstream documents alone count, a remote given a URL
//     empties its cache once, and what queues and awaits a renewal.
//   - work_test.go: derived work and reindexes; fault_test.go,
//     guard_test.go and the *_absent_test.go files: store failures, write
//     guards and races.
//   - gate_test.go: the write gates with a fake gate, each create method
//     proceeding, refused and warned, modifiedRepoPath, the exemptions, no
//     allocation for an unwanted write, the transaction guard and the
//     payloads; archive_restore_test.go adds a refused restore unit;
//     gate_property_test.go the property gates, per key, refused, warned
//     and exempt.
//   - snapshot_parity_test.go (package item_test): the item service's
//     non-unique snapshot rule matches the Maven slice's.
//   - evidence_test.go: the evidence gate's matrix; every client write
//     refused with nothing stored, begun or reported; the paths a format, a
//     worker and an archive restore choose; a whole repository deleted,
//     copied and moved around the folder; and the port's writes, refusals,
//     faults and subject lookups. TestUnitCurrentEvidenceDigests: files,
//     folders, missing paths and a failing store.
//   - evidence_entity_test.go: TestUnitPutEntity, an entity's placeholder
//     stored once, what is in its place never replaced, and each failure
//     storing nothing.
//   - evidence_lifecycle_test.go: TestUnitEvidenceFollowsDelete and
//     TestUnitEvidenceFollowsTransfer, a file's evidence trashed, removed,
//     copied and moved with it; TestUnitEvidenceFollowsOrNothingDoes, each
//     store failure leaving file and evidence as they were;
//     TestUnitCompanionsCostOneRead, the one read a repository without
//     evidence pays; TestUnitRestoreEvidence, TestUnitEvidenceFileInfo and
//     TestUnitEvidenceFileEventsOfAMember.
//   - archive_evidence_test.go: TestAccArchiveTakesEvidence and
//     TestAccArchiveRestoreBringsEvidence, a file's evidence archived and
//     restored with it; TestAccArchiveCompanionsRollBack, each store
//     failure leaving file and evidence wholly hot or wholly archived;
//     TestAccArchiveCompanionsChangeDuringStaging;
//     TestUnitArchivedEvidenceIsHidden, the restore selections;
//     TestUnitArchiveWithoutEvidenceCostsOneRead and
//     TestUnitArchiveCompanionEdges.
//   - evidence_overwrite_test.go: TestAccUnderiveRemovesEvidence;
//     TestUnitKeepEvidence, a removal that is half of an overwrite;
//     TestUnitFolderDeleteTakesEvidenceBelow and
//     TestUnitFolderMoveTakesEvidenceBelow, evidence about paths that hold
//     no file, by whole path segments; TestUnitShareEvidence.
//   - evidence_cache_test.go: TestUnitCacheKeepsEvidence, every removal a
//     cache makes on its own; TestUnitCacheDeletionTakesEvidence, a
//     client's delete of a cached file, an evicted path and a folder, and
//     its store failures; TestUnitCopyFromCacheCarriesEvidence.
package item
