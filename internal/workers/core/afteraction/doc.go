// Package afteraction runs AFTER_* workers after their operation has
// committed: from the durable event bus, and from Dispatch for producers
// that are not events.
//
// # Role
//
// workers module, core layer. The module builds Service over the engine
// (core/execute), subscribes it to the event bus with Service.Subscribe
// and registers Service.Run as the work handler of Kind; internal/app
// makes the subscription before the bus freezes and binds Dispatch into
// workers/api.Workers.
//
// # Inputs
//
//   - Committed artifact.deployed, artifact.cached, artifact.copied,
//     artifact.moved and artifact.deleted events
//     (artifacts/api.ArtifactEvent), and property.added and
//     property.deleted events (artifacts/api.PropertyEvent), delivered to
//     the Consumer "workers.after-actions" inside the event's transaction.
//   - Dispatch calls with an action, the artifact and a prepared payload,
//     and Downloads.After calls from the download routes
//     (artifacts/api.AfterHook).
//   - The workers store, the repositories' classes (artifacts/api), the
//     work queue, the engine, and the artifacts' properties
//     (artifacts/api.PropertyReader) for AFTER_COPY, AFTER_MOVE and
//     AFTER_PROPERTY_CREATE.
//
// # Outputs
//
//   - One Kind ("workers.run-after") work item per matching worker and
//     event, keyed <worker>/<delivery key> (or a random suffix for
//     Dispatch), carrying its own copy of the event.
//   - One engine run per item with trigger "event", triggered by the
//     event's actor, with the input AfterCreateRequest,
//     AfterTransferRequest (AFTER_COPY, AFTER_MOVE), AfterDeleteRequest,
//     AfterPropertyCreateRequest or AfterPropertyDeleteRequest.
//
// # Invariants
//
//   - The consumer reads the store only and queues; no worker runs inside
//     the creating transaction or the event's (baseline rule 13).
//   - A redelivered event queues the same keys again, which the queue
//     merges; two events never share a key.
//   - With no matching worker nothing is queued.
//   - Folders and raw cache representations trigger no AFTER_CREATE [I];
//     a remote cache fill does [I]; so does a server write, such as a
//     replication apply [I].
//   - At run time a worker that is gone, disabled, blocked, or saved under
//     another action since is not run [I]. Script failures and limit
//     breaches are final; only execute.ErrRetry failures are retried by
//     the queue, which parks them after its attempts.
//   - Runs are not ordered across items or workers [I]; the engine's
//     single flight runs one execution of a worker at a time.
//   - AFTER_COPY and AFTER_MOVE run per copied or moved item, folders
//     included, filtered on the source [I]; AFTER_DELETE runs per deleted
//     file, a repository's removal included, matched by key once the
//     repository is gone [I].
//   - AFTER_PROPERTY_CREATE and AFTER_PROPERTY_DELETE run per committed key
//     transition, whatever made it [I]; the event carries no values, so
//     AFTER_PROPERTY_CREATE's values are read when it runs, empty once the
//     key or the item is gone [I], and a failed read is retried.
//   - A worker that creates files from AFTER_CREATE triggers itself;
//     nothing prevents it [I], and the back-off and single flight bound it.
//
// # References
//
//   - Decision 0026: docs/research/decisions/0026-workers-runtime.md,
//     Hook points.
//   - Decision 0033: docs/research/decisions/0033-persistent-work-queue.md.
//   - Research 17, the action table: AFTER_CREATE is async, returns a
//     message only, and its filter is mandatory.
//   - https://github.com/weaveplatform/artifactweave/issues/2257 (HOOK-02).
//
// # Status
//
// Implemented P17 (HOOK-02): artifact.deployed and artifact.cached for
// AFTER_CREATE, and Dispatch. HOOK-04 (#2259): artifact.copied,
// artifact.moved and artifact.deleted for AFTER_COPY, AFTER_MOVE and
// AFTER_DELETE. HOOK-05 (#2260): property.added and property.deleted for
// AFTER_PROPERTY_CREATE and AFTER_PROPERTY_DELETE. HOOK-06 (#2261):
// repository.created, repository.updated and repository.deleted for
// AFTER_REPO_CREATE, AFTER_REPO_UPDATE and AFTER_REPO_DELETE, matched by
// the class the event records and without path patterns
// (payload_repository.go). HOOK-07 (#2262): build.uploaded for
// AFTER_BUILD_INFO_SAVE, unfiltered, with the run's document read by its
// identity when the worker runs (payload_build.go). HOOK-10 (#2265)
// stages AFTER_REMOTE_DOWNLOAD through Downloads.After. HOOK-09 (#2264): Downloads (after_download.go), the
// artifacts/api.AfterHook that queues AFTER_DOWNLOAD and
// AFTER_DOWNLOAD_ERROR through Dispatch off the request, dropping a
// payload's largest headers to fit the limit.
//
// # Testing
//
// afteraction_test.go drives the consumer over the in-memory store with a
// fake queue, and Run with a fake engine; transfer_test.go does the same
// for the copy, move and delete topics, property_test.go for the property
// topics, repository_test.go for the repository topics and build_test.go
// for build.uploaded; after_download_test.go drives Downloads over the
// in-memory store. TestAccWorkersAfterCreateOverStores,
// TestAccWorkersCopyMoveDeleteOverStores,
// TestAccWorkersPropertiesOverStores, TestAccWorkersRepositoryOverStores,
// TestAccWorkersBuildInfoOverStores and
// TestAccWorkersAfterDownloadOverStores run them in the application over
// SQLite and PostgreSQL.
package afteraction
