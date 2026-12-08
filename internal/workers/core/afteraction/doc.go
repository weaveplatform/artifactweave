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
//   - Committed artifact.deployed and artifact.cached events
//     (artifacts/api.ArtifactEvent), delivered to the Consumer
//     "workers.after-actions" inside the event's transaction.
//   - Dispatch calls with an action, the artifact and a prepared payload.
//   - The workers store, the repositories' classes (artifacts/api), the
//     work queue and the engine.
//
// # Outputs
//
//   - One Kind ("workers.run-after") work item per matching worker and
//     event, keyed <worker>/<delivery key> (or a random suffix for
//     Dispatch), carrying its own copy of the event.
//   - One engine run per item with trigger "event", triggered by the
//     event's actor, with the AFTER_CREATE input AfterCreateRequest.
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
// AFTER_CREATE, and Dispatch. HOOK-04 to HOOK-07 add their topics to the
// same consumer; HOOK-09 and HOOK-10 call Dispatch.
//
// # Testing
//
// afteraction_test.go drives the consumer over the in-memory store with a
// fake queue, and Run with a fake engine; TestAccWorkersAfterCreateOverStores
// runs both in the application over SQLite and PostgreSQL.
package afteraction
