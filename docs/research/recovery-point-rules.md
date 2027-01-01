# Recovery-point rules for backup and restore

Read at artifactweave `1b59404d976f71a209fb8b72f852132e9315a60c`, 2026-12-10. The comparison target is self-managed Artifactory 7.x, with the 7.161.32 research baseline and 7.161.26 OSS source. [D] means JFrog documentation and [S] means published source. The operating rules below describe artifactweave at the revision read. [Research target and sources](README.md#target-version-and-sources).

## Recovery point

1. Keep one database state, every hot and cold blob it references, the effective application configuration and all versions of the master key used by its sealed values.

   See [OpenRuntime opens the metadata store and both tiers](../../internal/app/runtime.go), [Keyring](../../internal/app/platform.go), [Terraform state Reseal](../../internal/artifacts/core/terraformstate/reseal.go), [archive namespace and storage](decisions/0024-cold-storage-tier.md).

2. Take the database snapshot first and copy the blob stores second, keeping Artifactweave stopped throughout both copies.

   [D] JFrog gives this instruction. “Take database snapshots before copying the filestore, and perform both operations close together.” Extra bytes published after a database snapshot have no item in that snapshot and, if unindexed, can eventually be collected. A later database can name bytes absent from an earlier copy. Even a later copy can lack the earlier database's bytes if collection continued. [JFrog component backups](https://docs.jfrog.com/installation/docs/backups.md#backing-up-large-instances) · [Collector.collectOrphans and collectIndexed](../../internal/artifacts/core/gc/gc.go).

3. Check both the metadata and an unconditional download of a known file when verifying a restore.

   For a readable local generic file on filesystem storage, the storage API can report the item while an ordinary GET returns **HTTP 500** if its indexed SHA-256 is missing. An unknown path returns 404. A checksum, conditional response or redirect alone does not read the content. [Kit.serveFile](../../internal/artifacts/adapters/http/itemkit/items.go) · [TestUnitAfterDownloadStatuses](../../internal/artifacts/adapters/http/itemkit/download_outcome_test.go).

## Stores and directories

1. Resolve the following paths from the effective configuration before stopping the application and preserve their association with this recovery point.

   See [Config.SQLitePath, DatabaseDSN, BlobRoot and BlobDirectories](../../internal/app/config/config.go), [blob and mirror configuration](../../internal/app/config/blob.go), [DistributionImportDir and DistributionExportDir](../../internal/app/config/distribution.go).

| Store or path | Contents | Include and copy |
|---|---|---|
| SQLite file | Metadata, identities, references, leases, work and schedules | Yes for SQLite. Copy the stopped file at the resolved path, normally `<data_dir>/artifactweave.db`. |
| SQLite `-wal` | WAL frames, potentially including committed transactions | Copy beside the stopped database if present, keeping its basename. |
| SQLite `-shm` | WAL shared-memory index | Copy its matching sidecar if present. Never combine files from different snapshots. |
| PostgreSQL database | The same metadata on PostgreSQL | Yes for PostgreSQL. Dump the whole database with the application stopped and PostgreSQL available. [OpenDB and pgx](../../internal/platform/sql/postgres/postgres.go) · [Database](../../internal/app/config/database.go). |
| Hot filesystem root | Content-addressed artifact, metadata and sealed state bytes | Yes. Copy the resolved root, normally `<data_dir>/blobs`, with its entire contents. |
| Named hot stores | Bytes in independently configured stores | Yes. Copy each configured root (default parent `<data_dir>/blob-stores`) or bucket/prefix. |
| Mirror members | Individual copies and durable uploads, with placements recorded in the database | Yes. Preserve every configured member's contents, name, layout and database placement records. [Mirror configuration and data](../operations/backup-restore.md). |
| Cold filesystem root | Archived content | Yes when configured. Copy the resolved root, normally `<data_dir>/cold-blobs`. |
| Named cold stores | Cold member contents | Yes when configured. Copy each configured root (default parent `<data_dir>/cold-blob-stores`) or bucket/prefix including mirror members. |
| `<data_dir>/multipart` | Local parts awaiting assembly | Preserve to resume live multipart sessions. Copy while stopped alongside the corresponding database and backend staging. Startup sweeps directories whose session is gone. [Service.PutPart, Complete and Sweep](../../internal/artifacts/core/multipart/multipart.go) · [OpenRuntime](../../internal/app/runtime.go). |
| `distribution.import_dir` or `<data_dir>/import` | Operator-supplied or spooled ZIPs | Preserve to resume admitted imports or keep their inputs. Copy the directory while stopped. [Importer.Run and openArchive](../../internal/releases/core/bundlev1/import.go). |
| `<data_dir>/export/release_bundles` | Completed release-bundle ZIPs | Preserve to recover existing exports with their database status. Copy while stopped. [Exporter.finish and Status](../../internal/releases/core/bundlev1/export.go). |
| `<data_dir>/initial-admin-password` | Generated first-start plaintext bootstrap credential | Existing principals authenticate from the database. Retain separately as a secret only if the operator still relies on this file. [InitialPasswordFile and seedPrincipals](../../internal/app/seed.go). |
| Files named in configuration | E.g. CloudFront private signing key and GCS credentials | Retain their protected contents or the secret-store versions that can reprovision them to the configured paths. [CloudFront.PrivateKeyFile and BlobGCS.CredentialsFile](../../internal/app/config/blob.go). |
| Application configuration | Settings, path overrides, named backends, deployment flags and environment overrides | Yes. Preserve the deployed configuration and overrides, including external secret references, as protected configuration. [CLI load](../../cmd/artifactweave/main.go) · [configuration reference](../operations/configuration-reference.md). |
| Master key material | Active key and previous key during a rotation | Yes. Escrow separately from ordinary backup storage and record the secret version identifiers without printing key material. [Keyring](../../internal/app/platform.go). |

2. Copy SQLite files only after the last connection closes and include any remaining sidecars.

   The driver selects WAL, synchronous NORMAL and IMMEDIATE transactions. Its pinned modernc driver calls SQLite's close API when the last connection closes. On a normal last clean close SQLite checkpoints and removes the WAL and shared-memory files by default. An unclean close can leave them behind. Independent copies during writes can mix a database and WAL from different instants. [sqlite.DSN and OpenDB](../../internal/platform/sql/sqlite/sqlite.go) · [modernc v1.64.0 conn.Close](https://gitlab.com/cznic/sqlite/-/blob/v1.64.0/conn.go#L1123) · [SQLite WAL file lifetime](https://sqlite.org/wal.html#the_wal_file).

## Garbage-collection window

1. Treat a live indexed hot blob with zero references as eligible for collection when `created_at <= pass_time - gc.grace_period`.

   Overwrite releases the previous hash within the write transaction. A delete into trash retains its reference until the trash entry is purged (expiry follows `trashcanConfig.retentionPeriodDays`), and emptying trash or bypassing it releases the reference. Other paths may still hold the same bytes. SQL `Unref` changes the count without resetting creation time. A blob created days ago can therefore disappear on the first pass after its last reference drops, even in the same pass that purges its trash entry. [Item write](../../internal/artifacts/core/item/item.go) · [trash purge](../../internal/artifacts/core/trash/trash.go) · [blobIndex.Unref and Unreferenced](../../internal/artifacts/adapters/sql/blobs.go) · [Collector.Run and collectIndexed](../../internal/artifacts/core/gc/gc.go) · [TestUnitTrashPurgedThenCollected](../../internal/artifacts/core/gc/gc_test.go).

2. Measure the grace period for **unindexed** hot bytes from the collector's first observation of the orphan.

   The walk remembers observations in memory, rechecks the index before deletion and forgets the observation when a live row appears. A restart can delay orphan cleanup. The default grace is one hour. [Collector.collectOrphans and DefaultGrace](../../internal/artifacts/core/gc/gc.go).

3. Assume that the first scheduled cold sweep after archive expiry can delete the archived bytes when it drops the last reference.

   The run uses its start time as the expiry cutoff, removes expired rows, marks the last reference deleting and attempts deletion within the same sweep. The grace setting governs orphan checks on this tier. A manual hot GC pass does not invoke cold expiry. [Purger.Run](../../internal/retention/core/archive/purge.go) · [Cold.Sweep and releaseReference](../../internal/artifacts/core/gc/cold.go) · [markOrphans](../../internal/artifacts/core/gc/cold_orphans.go) · [finishColdDelete](../../internal/artifacts/core/gc/cold_delete.go) · [Collector.Scheduled](../../internal/artifacts/core/gc/policy.go).

4. Stop every Artifactweave process that can change the database or either tier before taking the database copy, and keep it stopped until the last byte copy finishes.

   There is no guaranteed positive interval after the snapshot for a running copy. Raising the grace period above the copy time cannot protect old hot blobs or expiring archives. Moving the cron expression leaves manual collection and other nodes able to run. An older database can use a later store only if **every** byte referenced by that database is still present and intact in its proper tier and required placement. Elapsed time proves no such inventory. [OpenRuntime and scheduledColdPurge](../../internal/app/runtime.go) · [collector](../../internal/artifacts/core/gc/gc.go) · [cold expiry](../../internal/artifacts/core/gc/cold.go). [D] JFrog explicitly disables GC on both servers for manual migration and documents collection of binaries after all path references disappear. Artifactweave has no backup pause switch. [JFrog restore instructions](https://docs.jfrog.com/installation/docs/backups.md#restoring-a-system-backup) · [JFrog maintenance](https://docs.jfrog.com/administration/docs/regular-maintenance-operations.md).

## Work queue replay

1. Expect pending work to run, interrupted leases to become eligible at their recorded expiry, and parked work to remain parked until its owner re-enqueues it.

   Leases default to two minutes (`work.lease`). Expired items can run immediately on restore. A new lease increments the generation, and a clean stop hands interrupted work back without charging an attempt. Local leases and completion records rewind with SQL. They cannot recall an SMTP message or an HTTP request already received elsewhere. [Work invariants](../../internal/platform/work/doc.go) · [decision 0033, delivery and leases](decisions/0033-persistent-work-queue.md).

2. Review overdue schedules and externally visible work before enabling peer, client and outbound traffic on a restored instance.

   Schedule rows retain their enabled state, revision and next fire. `Tick` enqueues overdue occurrences from their logical times in bounded passes and advances each position transactionally. `Execute` checks revision and lease. GC suppresses earlier fires when a later fire is already queued. Scheduled workers skip superseded logical fires and overlapping calendar branches. Other handlers apply their own admission, state or occurrence guards as shown below. [Service.Tick and Execute](../../internal/platform/schedule/service.go) · [Collector.Scheduled](../../internal/artifacts/core/gc/policy.go) · [worker Scheduler.Handle](../../internal/workers/core/schedule/scheduler.go).

The verdict describes **one replay against the restored state**. `safe` covers local repeatable work with a complete recovery point. `safe, repeats an outside effect` identifies a repeatable operation another system can still observe twice. `not safe` means replay can silently change another system's data or depends on operator reconciliation. A scheduled dispatcher and a reservation can appear in the table without being standalone queue handlers.

| Kind | Registration and implementation | What runs again | Verdict and reason |
|---|---|---|---|
| `archive.reindex` | item · [archiveReindexWork](../../internal/artifacts/core/item/archive_reindex.go) | Rebuild the archive repository index after verifying its incarnation and configuration. | `safe` — Obsolete requests complete without changing a replacement repository. |
| `reindex` | item · [reindexWork](../../internal/artifacts/core/item/work.go) | Re-run the selected repository format's indexer, including remote NuGet source validation where applicable. | `safe` — Rebuilds from the repository and checked source identity. |
| `reindex.noprops` | item · [reindexWork](../../internal/artifacts/core/item/work.go) | Rebuild the Opkg index while skipping property calculation. | `safe` — Recalculates derived entries. |
| `reindex.path` | item · [reindexWork](../../internal/artifacts/core/item/work.go) | Reindex the requested repository path. | `safe` — Rebuilds that part of the index. |
| `remote.cache-cleanup-schedule` | item · [scheduleCacheCleanup](../../internal/artifacts/core/item/cache_cleanup.go) | Find eligible remote caches and enqueue their cleanup. | `safe` — Jobs are keyed by repository and cache identity. |
| `remote.cache-cleanup` | item · [cacheCleanupWork](../../internal/artifacts/core/item/cache_cleanup.go) | Recheck current repository, last use and policy before evicting eligible cached entries. | `safe` — Already removed or newly used entries are skipped. |
| `remote.cache-renewal` | item · [cacheRenewalWork](../../internal/artifacts/core/item/cache_renewal.go) | Compare the recorded source of a project-scoped remote's cache with the current one and empty the cache in batches when they differ. | `safe`: It decides from the restored state. A cache of the current source is left alone, and a removed file is fetched again on demand. |
| `remote.cache-leaving` | item · [cacheRenewalWork](../../internal/artifacts/core/item/cache_renewal.go) | Empty, in batches, the cache of a remote that was project-scoped and was given a URL, after verifying its incarnation. | `safe`: The item is restored together with the cache it is owed for. It changes nothing for a replacement repository or for a remote that is project-scoped again. |
| `agentplugins.marketplace` | item / agentplugins · [Work](../../internal/artifacts/ecosystem/agentplugins/work.go) | Regenerate the marketplace manifest. | `safe` — Identical output is already current. |
| `alpine.index` | item / alpine · [Work](../../internal/artifacts/ecosystem/alpine/work.go) | Regenerate APK indexes from the packages present. | `safe` — The indexes are derived. |
| `conda.repodata` | item / conda · [Work](../../internal/artifacts/ecosystem/conda/handler.go) | Recalculate repodata for the requested subdirectory. | `safe` — Publication derives from indexed packages. |
| `cran.index` | item / cran · [Work](../../internal/artifacts/ecosystem/cran/handler.go) | Rebuild PACKAGES metadata. | `safe` — Reads the current package index. |
| `debian.index` | item / debian · [Work](../../internal/artifacts/ecosystem/debian/work.go) | Regenerate Debian distribution metadata. | `safe` — Uses the current distribution contents. |
| `debian.reindex-no-props` | item / debian · [Work](../../internal/artifacts/ecosystem/debian/work.go) | Reindex Debian metadata without recalculating properties. | `safe` — Repeats the same scoped rebuild. |
| `debian-snapshot` | debian/http · [RegisterDebianSnapshotWork](../../internal/artifacts/ecosystem/debian/http/debian_snapshot.go) | Recheck the credential and complete the named tagged snapshot. | `safe` — A matching finished snapshot marker suppresses duplicate publication. |
| `helm.index` | item / helm · [Work](../../internal/artifacts/ecosystem/helm/derived.go) | Rebuild the chart index. | `safe` — Recalculates from the available charts. |
| `luarocks.manifest` | item / luarocks · [Work](../../internal/artifacts/ecosystem/luarocks/manifest.go) | Regenerate the rock manifest. | `safe` — Derived from the repository. |
| `maven.metadata` | item / maven · [Work](../../internal/artifacts/ecosystem/maven/work.go) | Recalculate artifact or version metadata. | `safe` — Rebuilds derived Maven files. |
| `maven.plugins` | item / maven · [Work](../../internal/artifacts/ecosystem/maven/work.go) | Recalculate plugin-prefix metadata. | `safe` — Uses current plugin records. |
| `maven.snapshots` | item / maven · [cleanSnapshots](../../internal/artifacts/ecosystem/maven/cleanup.go) | Apply the current unique-snapshot retention limit. | `safe` — Only surplus builds still present are candidates. |
| `maven.remote-companion` | maven · [MavenEager.run](../../internal/artifacts/ecosystem/maven/remote_eager.go) | Recheck the request and fetch the missing Maven companion from upstream. | `safe, repeats an outside effect` — The upstream may see another read. |
| `npm.convert` | item / npm · [convert](../../internal/artifacts/ecosystem/npm/work.go) | Move unindexed tarballs to their canonical paths. | `safe` — An existing identical tarball is skipped and a conflicting one is reported. |
| `nuget.snapshots` | item / nuget · [cleanSnapshots](../../internal/artifacts/ecosystem/nuget/cleanup.go) | Prune surplus NuGet prereleases for the package. | `safe` — Reevaluates the current set before removal. |
| `nuget.symbols` | item / nuget · [symbolWork](../../internal/artifacts/ecosystem/nuget/symbols.go) | Refresh the symbol index for the queued local repository. | `safe` — Derives symbols from stored content. |
| `opkg.index` | item / opkg · [Work](../../internal/artifacts/ecosystem/opkg/handler.go) | Regenerate feed indexes. | `safe` — Derived from current packages. |
| `rpm.index` | item / rpm · [Work](../../internal/artifacts/ecosystem/rpm/handler.go) | Rebuild RPM repository metadata. | `safe` — Recalculates from repository contents. |
| `remote.smart` | smart · [statistics](../../internal/artifacts/core/remote/smart/smart_statistics.go) | Refresh properties or submit claimed download counts to the upstream. | `not safe` — A restored pre-claim row can submit an already received increment again. |
| `remote.smart.registry` | smart · [statistics](../../internal/artifacts/core/remote/smart/smart_statistics.go) | Run the registry variant of property refresh or statistics submission. | `not safe` — The upstream statistics protocol has no idempotency key. |
| `project.storage-warning` | app / project · [WarningDelivery.Handle](../../internal/access/core/project/warning_delivery.go) | Deliver a restored project's warning through SMTP. | `safe, repeats an outside effect` — A receipt already seen outside the restored database can repeat. |
| `configuration.storage-quota-warning` | app / quota · [Delivery.Handle](../../internal/configuration/core/quota/delivery.go) | Recheck and send the global storage warning. | `safe, repeats an outside effect` — The mailbox can already contain the message. |
| `federation.stream-send` | sync · [Dispatch](../../internal/federation/core/sync/send.go) | Push entries and update the acknowledged cursor. | `not safe` — Reused sequences are checked by entry id. Pruned positions with no acknowledgement have the limit in (a)–(c). |
| `federation.stream-pull` | sync · [PullFrom](../../internal/federation/core/sync/pull.go) | Fetch entries after the local applied marker. | `not safe` — The sender judges the reported checkpoint and the receiver checks each entry. The pruned-position limit in (a)–(c) still applies. |
| `federation.stream-blob-fetch` | sync · [RetryFetch](../../internal/federation/core/sync/blobs.go) | Retry missing bytes and publish only to waiting references. | `safe, repeats an outside effect` — Content is checked by digest, but the peer can see another fetch. |
| `federation.stream-sweep` | sync · [Sweep](../../internal/federation/core/sync/prune.go) | Requeue owed sends, pulls and flagged resync runs. | `safe` — This scan schedules keyed work. The delivery verdicts apply to those jobs. |
| `federation.stream-prune` | sync · [Prune](../../internal/federation/core/sync/prune.go) | Prune acknowledged or expired prefixes and idle snapshots. | `not safe` — Restored cursors need reconciliation before they justify retiring history. |
| `federation.stream-full-sync` | sync · [FullSync](../../internal/federation/core/sync/fullsync.go) | Compare a peer snapshot, reconcile pages and catch up. | `not safe` — A forced run can remove receiver-only files. An authorized reset adopts the snapshot checkpoint even when it moves the receiver back. |
| `federation.stream-recover` | sync · [Recover](../../internal/federation/core/sync/recover.go) | Retry deliveries, including pulls when forced. | `not safe` — Triggers the same position checks and retention limits as a send or pull. |
| `federation.config-sync` | federation / federated · [Sender.Send](../../internal/federation/core/federated/sync.go) | Send restored membership configuration to peers. | `not safe` — An old member list can disagree with a peer's current configuration. |
| `federation.full-sync-request` | federation / federated · [Resyncer.Send](../../internal/federation/core/federated/fullsync.go) | Ask a member to sync from the restored source. | `not safe` — An older request loses authority to reset divergence on restart. A forced snapshot of a peer judged compatible can still remove receiver-only data. |
| `federation.access-broadcast` | federation / accessfed · [SendBroadcast](../../internal/federation/core/accessfed/targets.go) | Request an authoritative access snapshot for selected targets. | `not safe` — An older request loses reset authority on restart. A compatible target still takes the source's authoritative snapshot. |
| `federation.distribution-retire` | federation / distfed · [Retire](../../internal/federation/core/distfed/retire.go) | Check and retire complete or stalled per-job streams. | `not safe` — Retirement uses restored job state and positions on a stream with no snapshot recovery. |
| `federation.repo-tombstone-prune` | federation / federated · [PruneTombstones](../../internal/federation/core/federated/stream.go) | Expire old repository change tombstones. | `safe` — Reapplies the configured age policy to locally retained markers. |
| `federation.pairing-nonce-prune` | federation · [PruneNoncesKind](../../internal/federation/module_pairing.go) | Remove expired pairing nonces. | `safe` — Expired entries remain ineligible by time. |
| `federation.peer-probe` | federation / pairing · [Probe](../../internal/federation/core/pairing/liveness.go) | Read peer status and update local liveness. | `safe, repeats an outside effect` — Repeats signed status requests. |
| `federation.token-key-share` | federation / pairing · [ShareTokenKeys](../../internal/federation/core/pairing/token_keys.go) | Send the restored instance's token verification keys to reachable Access peers. | `not safe` — The receiver replaces the imported set and can relearn retired keys. |
| `replication:run` | federation / replication · [Execute](../../internal/federation/core/replication/worker.go) | Resume the run and transfer, update or remove target content under its policy. | `not safe` — The remote target may already have processed the run or changed since. |
| `replication:target` | replication · [Ownership.Claim](../../internal/federation/core/replication/ownership.go) | Reserve a target for a logical replication run. | `safe` — No handler sends work under this kind. A claimant must acquire a fresh lease generation. |
| `releases.store-bundle` | releases / bundlev1 · [Storer.Run](../../internal/releases/core/bundlev1/store.go) | Materialize the signed version's artifact view. | `safe` — Checks the version and publishes content-addressed items. |
| `releases.export-bundle` | releases / bundlev1 · [Exporter.Run](../../internal/releases/core/bundlev1/export.go) | Write a ZIP to a temporary path and rename it for the still-running export. | `safe` — Finalization checks the export record. Preserve completed exports as files. |
| `releases.import-bundle` | releases / bundlev1 · [Importer.Run](../../internal/releases/core/bundlev1/import.go) | Reopen and validate the queued ZIP, then place its bundle. | `safe` — Success removes the input, so a replay can find the ZIP gone. It then keeps the run's outcome when the import's receipt reads `COMPLETED` and, unless it was a dry run, the version is placed as received; a request records `IN_PROGRESS` in the transaction that enqueues it, so that receipt is the replayed item's own. An import with no completion still records FAILED for the missing ZIP and places nothing ([#2396](https://github.com/weaveplatform/artifactweave/issues/2396)). |
| `releases.receive-bundle` | releases / distribution · [Receiver.Run](../../internal/releases/core/distribution/receive.go) | Settle the staged bundle delivery or delete and publish its status. | `not safe` — Local receipts rewind and peers can already have processed a different status for the stream. |
| `releases.remove-distributed-version` | releases / distribution · [RunRemoveSource](../../internal/releases/core/distribution/delete.go) | Remove a source version after the tracker's target deletes settle. | `not safe` — The restored tracker's view of edge outcomes can be stale. |
| `cleanup:run` | retention / cleanup · [Executor.Execute](../../internal/retention/core/cleanup/executor.go) | Resume cleanup discovery and guarded removal from the stored progress. | `not safe` — Local progress commits with removal. Federated cleanup also depends on current peer exclusion and outcome records. |
| `archive:run` | retention / archive · [Runs.Execute](../../internal/retention/core/archive/execution.go) | Resume the next unsettled archive unit. | `safe` — Lease fences and stored progress guard publication, with both hot and cold tiers restored. |
| `archive.restore` | retention / restore · [Service.Execute](../../internal/retention/core/restore/execute.go) | Resume the next restore unit and check the destination and worker gate. | `not safe` — Local publication is fenced, but a configured BEFORE_CREATE worker can repeat an outside call before progress commits. |
| `workers.run-after` | workers / afteraction · [Service.Run](../../internal/workers/core/afteraction/afteraction.go) | Revalidate and execute the matching after-action script. | `not safe` — An arbitrary outside call can already have taken effect. |
| `workers.scheduled` | workers / schedule · [Scheduler.Handle](../../internal/workers/core/schedule/scheduler.go) | Execute the admitted worker occurrence unless disabled, overlapped or superseded. | `not safe` — A previously successful script may repeat an irreversible outside call. |
| `workers.prune-history` | workers / history · [Pruner.Prune](../../internal/workers/core/history/prune.go) | Remove worker history past its retention limit. | `safe` — Only remaining records eligible by age/count are selected. |
| `schedule:run` | schedule · [Service.Execute](../../internal/platform/schedule/service.go) | Admit a stored trigger against its current schedule revision and lease. | `safe` — Dispatch is fenced locally. The specific owner's effect has the verdict below. |
| `events.dispatch/workers.after-actions` | events / afteraction · [Service.consume](../../internal/workers/core/afteraction/afteraction.go) | Hand matching events to worker jobs before acknowledging the event. | `safe` — The handoff and acknowledgement are transactional. The later script is a separate outside-effect boundary. |
| `storage:gc` | gc · [Collector.Scheduled](../../internal/artifacts/core/gc/policy.go) | Collect hot garbage and run scheduled cold expiry, skipping a fire superseded in the queue. | `safe` — A complete recovery point has all bytes needed by retained live references. |
| `access:token-expiry` | access / token · [SweepExpiry](../../internal/access/core/token/expiry.go) | Sweep at the current time and record notices for eligible token expirations. | `safe` — An existing notice suppresses duplicates in the restored database. The notice mark and queued BEFORE_TOKEN_EXPIRY work commit together. |
| `replication:single` | federation / replication · [Coordinator.Scheduled](../../internal/federation/core/replication/coordinator.go) | Admit the scheduled replication occurrence. | `not safe` — An absent local completion can admit a run whose remote effects already happened. |
| `releases.bundle-retention` | releases / retention · [ScheduledRun](../../internal/releases/core/retention/service.go) | Apply retention to eligible, unprotected release versions. | `safe` — Rechecks retained versions and fences local deletion. |
| `cleanup:package` | retention / cleanup · [ScheduledRun](../../internal/retention/core/cleanup/runs.go) | Admit the due policy occurrence under its revision. | `safe` — The occurrence identifies the local run. Check the separate cleanup execution verdict. |
| `archive:retention-v1` | retention / archive · [ScheduledRun](../../internal/retention/core/archive/admission.go) | Admit the legacy archive policy occurrence. | `safe` — Current policy and occurrence checks govern the local run. |
| `archive:smart-v2` | retention / archive · [ScheduledRun](../../internal/retention/core/archive/admission.go) | Admit the Smart archive policy occurrence. | `safe` — The scheduled revision and occurrence guard duplicate admission. |

The registrations are in [item.Service.RegisterWork](../../internal/artifacts/core/item/work.go), [OpenRemoteSources (both Smart queues)](../../internal/artifacts/module.go), [handleStorageWarnings](../../internal/app/runtime.go), [sync.Engine.Register](../../internal/federation/core/sync/work.go), federation [membership](../../internal/federation/bind_membership.go), [streams](../../internal/federation/module_streams.go), [pairing](../../internal/federation/module_pairing.go) and [replication](../../internal/federation/module_execution.go), [releases](../../internal/releases/module.go), [retention](../../internal/retention/module.go), [restore](../../internal/retention/bind_restore.go), [workers](../../internal/workers/module.go) and [events.Bus.Subscribe and WorkKind](../../internal/platform/events/bus.go). The only production event-bus consumer here is `workers.after-actions`. A configured webhook and its delivery history can exist in SQL, but the vendor webhook dispatcher has no handler at this revision. [Event bus status](../../internal/platform/events/doc.go).

## Security state that moves backwards

1. Reconcile security changes since the backup against an audit trail retained independently of the failed instance before admitting clients or peers.

   Recovery restores the SQL records as they stood at the snapshot. The startup path reads these records and starts its services. It has no operation that recovers the missing security changes from a later audit log. Reapply the following changes using the administrative operations, then verify that an allowed credential works and a revoked one fails. Keep external identity-provider or peer state in the comparison. [OpenRuntime](../../internal/app/runtime.go) · [restored principals and permissions](../../internal/access/adapters/sql/identity.go) · [access restrictions](../../internal/access/adapters/sql/api_restriction.go).

| Change after the snapshot | Effect of restoring the snapshot | Evidence |
|---|---|---|
| Revoked access token | Its earlier token record can make a still-unexpired credential usable again. Revoke it again. Tokens issued only after the snapshot can lose their backing records. | [token.Service.Revoke, Verify and resolve](../../internal/access/core/token/token.go) |
| Deleted user or group, removed membership | The earlier account, groups and memberships return with their former privileges. Reconcile deletions and membership changes. | [users and groups](../../internal/access/adapters/sql/identity.go) |
| Changed password | The stored password hash returns to its earlier value. Reapply the reset through the account's authority. | [userArgs and scanUser](../../internal/access/adapters/sql/identity.go) |
| Changed permissions | Restored permission targets, actions, principals and project roles can grant access that was removed subsequently. | [Permissions](../../internal/access/adapters/sql/identity.go) · [project role persistence](../../internal/access/adapters/sql/projects.go) |
| Changed API restrictions | The user's earlier restriction and restriction history return. Restore the later intended policy. | [apiRestrictions.Get, Put and History](../../internal/access/adapters/sql/api_restriction.go) |
| Rotated signing, verification or repository key pairs | Earlier private material and trusted public keys return. Reconcile rotations with consumers and peers before trusting either side's keys. | [keys.UpdateKeypair and trusted keys](../../internal/access/adapters/sql/identity_keys.go) · [token.Service.Rotate](../../internal/access/core/token/keys.go) |
| Token expired after backup | Its record may reappear, but authentication checks expiry against the current clock. Restoring the row does not renew the token. | [Service.Verify, verifyJWT and VerifyExpired](../../internal/access/core/token/token.go) |

## Federation after a restore or a clone

1. Keep a restored member isolated until its operators and the operators of its peers have compared both directions of every stream, the files that must survive reconciliation, and the current trust relationships.

   A backup preserves the instance identity and peer credentials. It also saves each stream id, entry chain, cursor and applied marker. The rules below apply to backups taken on a release that writes these identifiers. Preserve unique files and current trust information on each side before choosing a recovery source. [Store](../../internal/platform/store/sql/outbox.go) · [Peer protocol](decisions/0021-peer-trust-and-sync-protocol.md).

(a) **Restored sender, push.** The sender compares the peer's stream and entry ids to its outbox. Reaching or passing the peer's sequence with different entries reports divergence. After restart even an idle sender checks the peer with an empty batch, retrying after downtime. A refused sender stops event delivery and retries its signed, empty divergence notice until confirmed. Both members report the error. Normal full syncs among full repository members preserve receiver-only files. Run one from the healthy member to recover its files on the restored member, and one from the restored member to reset its stream. Either order works. A forced snapshot from the restored sender removes files still missing there. A receiver-mode member always takes an authoritative snapshot. Recover later files onto the sender first. [Dispatch](../../internal/federation/core/sync/send.go) · [Full sync and data-loss table](decisions/0021-peer-trust-and-sync-protocol.md).

(b) **Restored receiver, push.** A healthy origin judges the lower checkpoint returned by a restored receiver. Matching entries allow ordinary replay. A compatible checkpoint behind the retained range can start a snapshot. A foreign checkpoint requires a fresh operator request. The receiver adopts its snapshot checkpoint even if its sequence moves back, then returns the one-time receipt to the origin. The origin atomically acknowledges that checkpoint and clears divergence. Check both sides' files and failed fetches after recovery. [Position checks](../../internal/federation/core/sync/identity.go) · [Snapshot adoption](../../internal/federation/core/sync/fullsync.go).

(c) **Pull, Access and Distribution.** The origin judges the pulling peer's stream id, sequence and entry id before serving a page. A diverged puller continues checking. An operator reset makes its next pull return 410 so it can take the authorized snapshot even when the origin cannot contact it. A pull from the position a completed reset replaced also returns 410 and records nothing: a puller restored to that position then asks for a snapshot, which is refused and records divergence on both sides, and a pull the reset overtook is dropped by a puller that has adopted the snapshot. A full member keeps its later files with `fullSync` and discards them with `forceFullSync`. If the sender restarts between pages, the receiver keeps changes already applied and reports divergence. Review those changes before repeating the operator request. An Access target needs an operator's `full_broadcast` from the source. Preserve or recreate later source entities first. Tokens cannot be recreated with the same value. Distribution has no reconciler. A diverged job's stream stays refused without deleting data or affecting other jobs and new distributions. Left alone, the source's job fails as lost at the retention window, or after twice it when the edge acknowledged every entry. `UNLOCK_STUCK` on the source ends it sooner with `Distribution stream diverged` and forgets its stream. Compare the edge's copy of the version, then redistribute it to that edge. [Events and PullFrom](../../internal/federation/core/sync/pull.go) · [Access ownership](../../internal/federation/core/accessfed/doc.go) · [Distribution jobs after a restore](../operations/backup-restore.md#distribution-jobs-after-a-restore).

(d) **In-progress recovery.** A run resumes from the persisted phase and page cursor. A vanished ordinary snapshot or changed page sequence can restart comparison with a fresh snapshot. Restored flags schedule outstanding runs, and recorded failed binary tasks retry their named SHA-256 against permitted sources before publishing. Post-backup tasks or outcomes can disappear locally even if another member already observed them. Compare active runs, flags, failed binaries and file digests on both sides before requesting a normal resync from the verified source. If the source no longer holds the bytes, recover them from a matched backup. For a diverged stream, renew the operator request from the verified source. [Resync and restart](../../internal/federation/core/sync/fullsync.go) · [Snapshot](../../internal/federation/core/sync/snapshot.go) · [Sweep](../../internal/federation/core/sync/prune.go) · [RetryFetch](../../internal/federation/core/sync/blobs.go).

(e) **Changed trust.** A later pairing vanishes locally, a removed one can return, and post-backup public token keys can disappear or be replaced if the restored peer reshares retired keys. Compare grants and key fingerprints with the independently retained audit trail on both sides, remove obsolete trust on each side, reinstate intended pairings and share the current keys from the correct issuer. Reachable Access peers receive a signed key update. A peer recorded as `pulled` receives the set at its next pairing. Dropping the last use case removes the peer and healthy outbound cursors. Removing a repository member also clears its healthy cursor, resync flags and run. Both paths preserve diverged cursors and per-origin applied markers. Whole-stream deletion removes those rows. Re-pairing restores trust but cannot cure a reused sequence. [Service.Unpair and Drop](../../internal/federation/core/pairing/service.go) · [ShareTokenKeys and ReceiveTokenKeys](../../internal/federation/core/pairing/token_keys.go) · [Forget](../../internal/federation/core/sync/recover.go) · [DeleteCursors and DeleteStream](../../internal/platform/store/sql/outbox.go).

(f) **Clone alongside a live original.** A plain restore is a replacement: both copies have the same instance ID, peer private key, token issuer and signing key, and archive namespace. A peer verifies either sender as the same origin, conflicting entry histories trigger divergence once the peer sees them, and authentication alone cannot identify which copy is the original. Fresh URLs, full sync and re-pairing do not create a second identity. A copy that must run beside its original is prepared, stopped and before its first start, by `artifactweave instance clone --from <original id> [--base-url <url>] [--dry-run]` (CLONE-01, [#2395](https://github.com/weaveplatform/artifactweave/issues/2395)). In one transaction it gives the copy a new instance ID, peer key pair and archive namespace, moves archived items and module events to them, rotates the token signing key, and discards every peer, pairing, membership, Access and platform federation, topology, distribution stream and peer stream, with peer tokens and token keys. It disables replications and scheduled and after-action Workers, drops queued peer, replication and distribution work, fails open source distribution jobs with `Instance was cloned` **[I]**, and writes `--base-url` over a stored `urlBase` and `federatedRepoUrlBase`. Users, tokens and content stay; token owners keep their pre-clone tokens under the previous issuer. The clone then pairs as a new instance. The original's peers never hear of it. It still shares the master key, signing keys for bundles and repositories, and the external systems its configuration names, so it needs its own blob and cold stores: two instances on one cold store can expire each other's bytes whatever their namespaces. JFrog resets a cloned node's Access `service_id` from a bootstrap marker file at its next start [KB "How to Reset the Access service_id"], [S] `AccessServiceImpl.initServiceIdAndReturnOldValue`; artifactweave keeps the effect with an explicit offline command. [CloneInstance](../../internal/app/clone.go) · [NewClone](../../internal/platform/instance/clone.go) · [EnsureInstance](../../internal/platform/instance/ensure.go) · [token signing keys](../../internal/access/core/token/keys.go) · [Receive](../../internal/federation/core/sync/receive.go) · [archive namespace](decisions/0024-cold-storage-tier.md) · [operator steps](../operations/backup-restore.md#restore-as-an-independent-clone).

(g) **Replacement at a new URL after the original is permanently stopped.** Keep the restored identity and keys. Update the advertised base URL, re-establish intended peering at that URL, and rewrite old repository member URLs on affected instances. The replacement operation requires a paired new base and propagates changed repository configurations. Verify both directions and keys before reopening traffic. For a current, consistent replacement these steps address reachability. An older backup still has (a)–(e)'s risks even at a correct new URL. Changing the address cannot repair history. [Service.Accept, grant and PeerBaseURL](../../internal/federation/core/pairing/service.go) · [Operations.ReplaceURL](../../internal/federation/core/federated/operations.go) · [REC-04](https://github.com/weaveplatform/artifactweave/issues/2358).

2. Preserve the evidence needed for comparison before pruning or forcing a full sync.

   Prune removes the leading entries acknowledged by all eligible receivers and entries aged out under outbox retention (default seven days), flags laggards, and prunes snapshots idle for an hour. Five limits qualify recovery. (1) After `federation.outbox_retention` expires, a healthy peer that lost an acknowledgement and stayed away can need an operator full sync. The sender can still confirm an ordinary snapshot after the head advances if it retains that peer's matching stream id, sequence and entry id. This cannot clear existing divergence. A peer with no recorded acknowledgement is accepted at a pruned position. A backup predating pairing or a peer removed and added again before detection can escape this check. Full members retain their files, but re-adding a receiver-mode member or Access target can automatically discard later files or entities missing from the sender. (2) A clone that sends nothing stays undetected. (3) A healthy peer absent through two resets needs a full sync because only one preceding stream id is retained. (4) Reset requests must postdate the start of this server process. Deployment-wide authority for several processes belongs to P35. (5) A restored host with a clock behind a saved request can honor that old request. Keep host clocks synchronized. [Engine.Prune and pruneStream](../../internal/federation/core/sync/prune.go) · [DefaultRetention and SnapshotIdle](../../internal/federation/core/sync/engine.go).

3. Use JFrog's documented member-recovery behavior only for the topology it describes.

   [D] JFrog describes repository federation for DR, treats security entities separately through Access Federation, and documents automatic full sync towards a receiving-only member when it is added or updated. A sender's full sync can remove a receiver-only local addition or restore a locally deleted file. After legacy offline removal the returning member can still need manual cleanup. [JFrog disaster recovery](https://docs.jfrog.com/installation/docs/backups.md#disaster-recovery) · [Receiving-only mode](https://docs.jfrog.com/artifactory/docs/configure-receiving-only-mode.md) · [Add and remove members](https://docs.jfrog.com/artifactory/docs/add-and-remove-federation-members.md). [S] In the 7.161.26 archive, `web/rest/src/main/java/org/artifactory/rest/resource/federation/FederatedRepoResource.java` methods `fullSync` and `forceFullSync` pass different force flags to the routing service. The OSS `DefaultFederatedFullSyncRepoServiceImpl` is a stub. The published resource exposes the operations. Behavior after a database rollback is unspecified by these sources. [JFrog source archive](https://releases.jfrog.io/artifactory/bintray-artifactory/org/artifactory/oss/jfrog-artifactory-oss/7.161.26/jfrog-artifactory-oss-7.161.26-sources.tar.gz) · [source map](40-federated-repositories-7x.md).

## Master key

1. Record the active version with each backup and retain its exact key material, plus the previous version during rotation, for the entire lifetime of the backup.

   The application builds its ring from `master_key` and `master_key_previous`, opens either version and seals with the highest version. Unprefixed keys are version 1. `crypt.Version(sealed)` reads the version from a stored ciphertext header, including a sealed Terraform state. This is a library operation, with no general operator inventory command. If the current production pair no longer covers the backup, restore in isolation under the recorded pair before rotating. Record versions and protected secret-store references separately from the bytes. [Keyring](../../internal/app/platform.go) · [ParseVersionedKey, Version and Open](../../internal/platform/crypt/crypt.go) · [rotation procedure](../operations/configuration-reference.md). [D] JFrog also requires a separately preserved master key to recover encrypted passwords. [JFrog master-key backup](https://docs.jfrog.com/installation/docs/backups.md#backing-up-large-instances).

2. Distinguish a missing configured key, a missing key version and different material at the right version when diagnosing startup.

   With no key, the CLI exits 1 with `error: config: master_key is required (set ARTIFACTWEAVE_MASTER_KEY)`. On an initialized ordinary database, opening the identity with different material reports `error: serve: start: instance identity: open instance.private_key "<instance-id>": crypt: sealed under a different master key: version N`. An absent version reports `crypt: sealed under an unknown key version: version N (the keyring holds [...])`. Other sealed settings read earlier may name a different first field. The listener opens only after the runtime has initialized. `openTokens` reads the identity before `openEventBus`. [serveCmd and main](../../cmd/artifactweave/main.go) · [run](../../internal/app/run.go) · [OpenRuntime](../../internal/app/runtime.go) · [openTokens](../../internal/app/modules.go) · [instanceStore.Get](../../internal/platform/store/sql/instance.go) · [Store.Unseal](../../internal/platform/sql/dialect/store.go) · [crypt.Open](../../internal/platform/crypt/crypt.go).

3. Restore encrypted Terraform state blobs together with the database that indexes their digests.

   `artifactweave keys rotate` re-seals both stored columns and state blobs under the active version and updates the state's checksum and blob reference. A newer database paired with an older state blob can therefore fail even when both keys are available. Removing a previous key from current production after rotation does not retire that key for an older backup. [RotateKeys](../../internal/app/platform.go) · [Service.Reseal](../../internal/artifacts/core/terraformstate/reseal.go) · [decision 0041, encryptStates](decisions/0041-terraform-backend.md).

## Cold tier

1. Copy the cold tier after the same database snapshot as the hot tier, keeping Artifactweave stopped through both copies.

   Archive records, cold blob references, placements and the stable namespace belong to the metadata database. Content lives in the configured cold store. Verify the former namespace via `GET /artifactory/api/retention/namespace`. A searchable archive row alone proves only metadata survived. Submit a representative archive restore and inspect the execution and destination bytes. A failed unit can report `cold_storage_unavailable` for an unavailable tier or `blob_unavailable` for a missing object. Read these codes from the operation's recorded failures. [decision 0024, Namespace](decisions/0024-cold-storage-tier.md) · [StageRestore](../../internal/artifacts/core/item/archive_restore_source.go) · [restore.failureReason](../../internal/retention/core/restore/execute.go) · [operator procedure and failure codes](../operations/cold-storage.md#find-and-restore-archived-files).

## Prescribed procedure

The commands below use single-node Linux, Bash, an existing service-manager unit, filesystem blob roots and the PostgreSQL client tools for the PostgreSQL case. Run with the privileges needed to preserve file permissions and as the database role permitted to dump or restore. On the restore host use the original filesystem layout, a fresh data directory and an empty, dedicated PostgreSQL destination. These are operator commands for an existing deployment, not additional Artifactweave CLI verbs.

Set each input to its deployment value before starting.

| Bash input | Value |
|---|---|
| `backup` | Absolute path of a **new** protected backup directory, outside every source directory. Transfer it securely to the restore host. |
| `unit`, `binary`, `config_file` | Actual Artifactweave service unit, installed executable and YAML file the unit loads. The unit's flags and environment must be recorded with its deployment configuration. |
| `key_versions` | Non-secret identifiers of the independently escrowed active key version and, during rotation, previous key version. Confirm both secrets are retrievable before the copy. |
| `roots` | Bash array of absolute paths to **every** configured filesystem root, including named hot and cold members. Include existing ancillary directories from the stores table when preserving their contents. Use nonoverlapping roots and keep their order. |
| `sqlite_file` | Resolved SQLite filename from `SQLitePath`, including any explicit override. |
| `database` | PostgreSQL database name on the appropriate host. Use libpq connection settings and a protected credential for the backup/restore role. The restored service's DSN must point to the restored database. |
| `release_binary`, `service_env`, `escrow_env` | Verified binary of the recorded release, path of the service's configured EnvironmentFile, and protected restore input for that file. Reprovision all recorded overrides and path credentials. Its master-key variables supply the original secret material with the recorded version prefixes. |

The following Bash functions are shared steps in the two procedures. A failing command stops the procedure. `record` starts a new backup, and `copy_roots` preserves the correspondence between store names, paths and contents. Use real directories or their resolved targets when constructing `roots`. Keep the text inventory free of credential values.

```bash
set -euo pipefail
umask 077
record() {
    mkdir -m 700 -- "$backup"
    "$binary" version > "$backup/release"
    cp -p -- "$config_file" "$backup/artifactweave.yaml"
    printf '%s\n' "$key_versions" > "$backup/key-versions"
}
copy_roots() {
    test "${#roots[@]}" -gt 0
    mkdir -- "$backup/roots"
    printf '%s\0' "${roots[@]}" > "$backup/root-paths"
    for i in "${!roots[@]}"; do
        test -d "${roots[i]}"
        mkdir -- "$backup/roots/$i"
        rsync -a -- "${roots[i]}/" "$backup/roots/$i/"
    done
}
restore_roots() {
    local i=0 root
    while IFS= read -r -d '' root; do
        mkdir -p -- "$root"
        rsync -a -- "$backup/roots/$i/" "$root/"
        i=$((i + 1))
    done < "$backup/root-paths"
}
```

**SQLite backup**

1. Record the release, deployed configuration and key versions with `record`. Retain the unit, its overrides and referenced credentials through the protected deployment/secret inventory. [versionCmd and configuration flags](../../cmd/artifactweave/main.go) · [Config.Load](../../internal/app/config/config.go).
2. Stop Artifactweave with `systemctl stop "$unit"` and wait for this command and every other process accessing these stores to finish. Leave the stores quiescent through step 4. [serveCmd signal handling](../../cmd/artifactweave/main.go) · [runRuntime and drain](../../internal/app/run.go).
3. Copy the SQLite database and each existing matching sidecar. [sqlite.DSN](../../internal/platform/sql/sqlite/sqlite.go).

   ```bash
   mkdir -- "$backup/sqlite"
   cp -p -- "$sqlite_file" "$backup/sqlite/db"
   for suffix in -wal -shm; do
       if test -e "$sqlite_file$suffix"; then
           cp -p -- "$sqlite_file$suffix" "$backup/sqlite/db$suffix"
       fi
   done
   ```

4. Copy all the stopped hot and cold roots with `copy_roots`. [Config.BlobDirectories](../../internal/app/config/config.go).
5. Restart Artifactweave with `systemctl start "$unit"`. [OpenRuntime](../../internal/app/runtime.go).

**PostgreSQL backup**

1. Record the release, deployed configuration and key versions with `record` and retain the same protected deployment inputs as for SQLite. [versionCmd and configuration flags](../../cmd/artifactweave/main.go).
2. Stop every Artifactweave process accessing the database or stores with `systemctl stop "$unit"`. Leave the PostgreSQL service running. [runRuntime](../../internal/app/run.go) · [postgres.OpenDB](../../internal/platform/sql/postgres/postgres.go).
3. Dump the entire database and wait for success. [PostgreSQL pg_dump](https://www.postgresql.org/docs/17/app-pgdump.html).

   ```bash
   pg_dump --format=custom --file="$backup/metadata.dump" "$database"
   ```

4. Keep Artifactweave stopped and copy every hot and cold root with `copy_roots`. [Config.BlobDirectories](../../internal/app/config/config.go) · [Cold.Sweep](../../internal/artifacts/core/gc/cold.go).
5. Restart Artifactweave with `systemctl start "$unit"`. [OpenRuntime](../../internal/app/runtime.go).

**Restore either database**

1. On an isolated fresh host, ensure the original identity cannot simultaneously serve this deployment or contact the same peers, install the same release with `install -m 0755 -- "$release_binary" "$binary"`, and compare `"$binary" version | cmp - "$backup/release"` before continuing. Leave Artifactweave stopped. [versionCmd](../../cmd/artifactweave/main.go) · [EnsureInstance](../../internal/platform/instance/ensure.go).
2. Restore the hot and cold blob roots and any selected ancillary directories with `restore_roots`. Match owner, access permissions and named-store layout for the restored service account. [Config.BlobDirectories](../../internal/app/config/config.go).
3. Restore the chosen metadata backend from this same backup. [sqlite.DSN](../../internal/platform/sql/sqlite/sqlite.go) · [PostgreSQL createdb](https://www.postgresql.org/docs/17/app-createdb.html) · [PostgreSQL pg_restore](https://www.postgresql.org/docs/17/app-pgrestore.html).

   SQLite, with a fresh target filename and no pre-existing sidecars:

   ```bash
   mkdir -p -- "$(dirname -- "$sqlite_file")"
   cp -p -- "$backup/sqlite/db" "$sqlite_file"
   for suffix in -wal -shm; do
       if test -e "$backup/sqlite/db$suffix"; then
           cp -p -- "$backup/sqlite/db$suffix" "$sqlite_file$suffix"
       fi
   done
   ```

   PostgreSQL, with the connection directed at the restore host and the restore role owning the new database:

   ```bash
   createdb "$database"
   pg_restore --exit-on-error --no-owner --dbname="$database" "$backup/metadata.dump"
   ```

4. Restore the configuration with `cp -p -- "$backup/artifactweave.yaml" "$config_file"`, provision the recorded credential files with their service access, and supply `ARTIFACTWEAVE_MASTER_KEY` and any needed `ARTIFACTWEAVE_MASTER_KEY_PREVIOUS` from escrow with `install -m 0600 -- "$escrow_env" "$service_env"`. Verify the database destination and bind/mount paths in the restored unit before starting. [RequireMasterKey and Config.Load](../../internal/app/config/config.go) · [Keyring](../../internal/app/platform.go).
5. Start Artifactweave with `systemctl start "$unit"` in the isolated environment. [run](../../internal/app/run.go).
6. Run the checks below with the expected values saved independently at backup time, and reconcile security state and outside effects before allowing normal traffic. [HTTP download](../../internal/artifacts/adapters/http/itemkit/items.go) · [token.Service.Verify](../../internal/access/core/token/token.go) · [cold restore](../operations/cold-storage.md#find-and-restore-archived-files).

| Check | Expected evidence |
|---|---|
| Readiness and identity | GET `/artifactory/api/v1/system/readiness` returns 200. GET `/artifactory/api/system/service_id` and `/artifactory/api/retention/namespace` return the recorded service and namespace values. |
| Hot artifact | Unconditional GET of a known readable local artifact returns 200, the recorded bytes and matching SHA-256 header. Compute the hash of the downloaded body independently. |
| Access tokens | Request a protected storage-info route with a known eligible, unexpired token. Expect 200. Repeat with an unexpired token revoked before the backup and expect 401. Reapply subsequent revocations before public access. |
| Sealed remote credential | Request a previously uncached known path through a controlled, authenticated remote repository. Verify the returned bytes and that the upstream accepted the expected identity without recording credential values. |
| Worker secret | Execute a controlled generic worker at `POST /worker/api/v1/execute/{worker-key}` that checks the stored secret and returns only a match boolean. Expect 200 and a match. |
| Sealed Terraform state | GET `/artifactory/api/terraform/remote/v2/state-versions/{state-version}/download`. Check the recorded serial and content under controlled access. [Backend round trip](../../test/acceptance/features/terraform_backend_api.feature). |
| Cold artifact | Submit `POST /artifactory/api/retention/restore` for a known, unexpired file into an empty test destination. Inspect that operation in `GET /artifactory/api/retention/restore/executions`, wait for successful completion, then download its destination and compare its digest. |
| Error record | Each successful recovery check returns its expected status. Investigate any unexpected 500 or failed archive unit before serving this recovery point. |

These procedures cover a single instance with filesystem stores. Bucket snapshots and mirror placement require the same stopped, database-first ordering and backend-specific qualification (P36 task 3). Multi-node recovery belongs to P35. Federation adds the checks in (a)–(g).

## Open items and owners

| Case | Rule today | Owner |
|---|---|---|
| Coordinated live backup / GC pause | Stop every Artifactweave writer through both copies. Hot age checks and cold expiry provide no online snapshot protection. | P36 |
| Backup command and completeness check | Inventory all roots, keys and credentials. Check representative objects. There is no built-in proof that every reference has bytes. Include bucket and mirror qualification. | P36 |
| Replaying security changes | Reapply later changes from an independently kept audit trail before reopening access. | P36 |
| External effects and ancillary files | Compare deliveries and import receipts with external outcomes and staged inputs before replay. Restore queued imports' source ZIPs, active upload parts and completed exports when needed. | P36 |
| Clone sharing external systems with its original | `artifactweave instance clone` gives the copy its own identity and discards the original's trust (f). It cannot see shared buckets, cold stores, LDAP or SMTP: give the clone its own. The report prints the configured store locations. | Operator |
| Several nodes sharing one database | Stop all writers before copying. Multi-node recovery qualification belongs to the HA phase. | P35 |
