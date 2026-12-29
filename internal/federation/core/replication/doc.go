// Package replication manages single push/pull configuration under current
// repository authority and fences worker bookkeeping with private revisions.
//
// # Role
//
// federation module, core layer.
//
// # Inputs
//
// Presence-aware Input, a shared metadata unit of work, current repository
// authority, secret-free ownership and canonical remote/proxy configuration.
//
// # Outputs
//
// Secret-safe View, stable public target identity, private change revisions,
// atomic bulk enablement and global pause controls. An omitted credential is
// merged before the store's whole-row replacement. WithTarget guards bounded
// metadata bookkeeping; it never holds a transaction over network I/O.
// The push path scope combines an exact requested root with repository-relative
// Ant include/exclude criteria; exclusions win for both enumeration and exact
// destination reconciliation. A path match grants no content permission.
// No scope holds a path of the evidence folder (artifacts/api.IsEvidencePath):
// the source lists none, so a syncDeletes run must not take the target's own
// for files the source lacks (P23 FND-03, #2763) [I].
// Target routes append escaped file-name segments to the configured repository
// and derive storage metadata routes under its deployment prefix. File names
// cannot become URL references or matrix/query parameters. These helpers perform
// no HTTP requests; the executing transfer must still enforce current authority,
// credentials, destination policy and durable acknowledgement checkpoints.
// Push supplies the bounded single-target driver over TransferSource and
// PushConnections. It records intents/cursors together, verifies destination
// content and properties, recovers unknown acknowledgements by observing remote
// state, and rechecks source/configuration/transport and work ownership before
// local success publication. All remote operations stay outside metadata
// transactions. Explicit missing statistics capability is refused at admission.
// Pull supplies bounded owning-cache transfer over artifacts/api.PullSource.
// It restores the original credential per step, recovers pending intents before
// advancing cursors, and records verified cache/removal results in the artifact
// owner's transaction. Current source/options/configuration and the final work
// fence guard publication; no-store/offline admission retains its refusal.
// ScheduleKind publishes private target-revision-bound Quartz positions in the
// same configuration transaction. Each enabled schedule retains its verified
// author reference; an identical retry preserves its logical fire. Credential,
// source, enablement and lifetime changes fence queued generations. Legacy
// configurations with no retained author stay unscheduled until an authenticated
// configuration/enablement write establishes that authority.
//
// Authority decides who may act, from current access state under the
// project guard: CurrentPolicy is Service's Authorize, CurrentStatusReader is
// StatusReader's Authorize, and RestoreTransferCaller is the Restore of Push,
// Pull, Coordinator and Worker, which reads the retained credential's current
// authority in one transaction and returns a context outside it. ProxyExists
// is Service's proxy check over the configuration store. PushPolicyKey
// creates once, and then reads, the private key that binds a push
// connection's policy revision.
//
// # References
//
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Full package
//     tree".
//   - Plan:
//     docs/implementation/plan.md#p11-projects-webhooks-retention-replication,
//     #p37-advanced-replication-and-interoperability.
//   - Context map: the federation row, restated in the module root's doc.go;
//     https://github.com/weaveplatform/artifactweave/issues/958 holds the
//     map.
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md,
//     "Placeholders".
//
// # Status
//
// Configuration is implemented by REP-01. REP-02 supplies source/progress
// contracts, the bounded driver, guarded target HTTP and application bindings.
// REP-03 supplies durable verified owning-cache pull, including native registry
// admission.
// REP-04 supplies guarded Quartz configuration/lifecycle positions and private
// author persistence, exclusive generation-fenced target ownership, and active
// transfer renewal/cancellation. Coordinator/Worker now restore original authors,
// admit distinct manual/stable Quartz lifetimes, and join actual push/pull
// checkpoints with idempotent selected-path evidence. StatusReader returns current
// target/repository lifetime history without opening credentials. Its HTTP route
// requires current Read covering the selected subtree. Public execute admits
// saved-config and per-run selection options with 202 after durable enqueue. Per-run
// credentials are separately sealed; explicit destinations need no saved configuration and
// share endpoint exclusion with stored runs. Remaining runtime qualification is open. Multi-push,
// event-triggered and binary-existence optimization remain P37. P15 DIST-02
// (#2094) refuses, on an edge, every save and run (edge.go, ErrEdge); the
// worker leaves a queued run as it is. P17 HOOK-12 (#2267) asks Push.Gate,
// the workers' artifacts/api Gate, before each item changes the target
// (push_workers.go): BEFORE_DIRECTORY_REPLICATION or
// BEFORE_FILE_REPLICATION before an upload, BEFORE_PROPERTY_REPLICATION
// before a property replacement and BEFORE_DELETE_REPLICATION before a
// delete, outside every metadata transaction. A STOP settles the item as
// skipped with ReasonWorkerRefused and the run goes on; a gate that cannot
// decide lets the item through. Pull asks no worker, and
// BEFORE_STATISTICS_REPLICATION's call site is P37's, with statistics.
//
// Authority, ProxyExists and PushPolicyKey moved here from the module root
// (DRIFT-03b).
//
// # Testing
//
// Core race tests cover intent/checkpoint rollback, checksum/property settlement,
// scoped reconciliation and current source/configuration/ownership fences.
// push_workers_test.go covers the four gate call sites with a fake gate:
// STOP, WARN and PROCEED, skip recording and continuation, the payload,
// fail-open and a crash between the gate and the mutation.
// test/server/federation exercises real source runtimes and separate target
// processes on SQLite/PostgreSQL, including native Maven effects, response loss,
// restart, current authority and target failures. TestAccPushSkipsEvidence
// there pushes a whole repository with syncDeletes off and on: no evidence
// file is sent, and the target's is not deleted.
package replication
