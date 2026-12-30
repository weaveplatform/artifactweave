// Package sync delivers outbox entries between peers (decision 0021,
// Ordered outbox): the sender's dispatchers and acknowledged cursors, the
// receiver's in-order, exactly-once apply, pull mode for an instance behind
// NAT, blob fetch with failed binaries, retention pruning that flags
// receivers left behind, and the snapshot full sync that brings them back.
//
// # Role
//
// federation module, core layer. It shares its name with the standard
// library's sync, so a file that needs both imports that one as gosync.
// It is generic over stream kinds: a Kind says who exchanges its streams
// and applies their entries; core/federated registers repo:<key> (FED-02).
// A kind that pauses a subscribed peer (Pauser) is sent nothing while it
// pauses, and the peer resumes from its acknowledged position. Optional
// AllowsPeer and AllowsStream policies additionally bind exchange to trust
// direction and current membership roles; regrant checks them in apply
// transactions. AuthoritativeSnapshot makes a receiver reconcile its local
// divergence even when a sender requests normal full sync.
//
// # Inputs
//
//   - Store: the peer records, the outbox with its cursors, applied markers
//     and failed fetches, the full-sync flags and this instance's identity,
//     in one unit of work.
//   - Registry: the stream kinds, each a Kind with its use cases per
//     Direction, its streams and subscribers, the content its streams
//     refer to, and its Applier; a kind that also lists its items
//     (SnapshotProvider) and reconciles them (Reconciler) takes part in
//     full sync.
//   - Remote: the signed peer client's push, pull, snapshot and blob fetch
//     (adapters/peer); blob.Store for content; the work queue.
//   - Batches, pull, snapshot, resync and blob requests from verified
//     peers, through the peer API's handlers (adapters/peer), and FED-04's
//     operator requests through FullSync, QueueRecovery and Forget.
//   - Retention, the window after which entries are pruned even if not
//     acknowledged (federation.outbox_retention, seven days by default), and
//     Priority, FED-04's dispatch order.
//
// # Outputs
//
//   - Append, which a producer calls in its change's transaction: the entry
//     with its sequence and clock time, and the dispatchers it starts.
//   - Dispatch (SendKind), PullFrom (PullKind), RetryFetch (FetchKind),
//     Sweep (SweepKind), Prune (PruneKind), Resync (FullSyncKind) and
//     Recover (RecoverKind) on the durable work queue, registered by
//     Register. A stream of higher Priority queues its dispatchers and
//     pulls PriorityLead earlier, so they are leased first.
//   - Receive, Events, Snapshot and Blob for the peer API's POST and GET
//     streams/{stream}/events, GET streams/{stream}/snapshot and GET
//     blobs/{sha256}, with ErrNoStream (404), ErrRefused (403),
//     ErrNoSnapshot (404), *ConflictError (409), ErrGone (410), ErrBusy
//     (503) and kernel.ErrInvalid (400).
//   - FullSync, run on the member a sender's fullSync or forceFullSync
//     asks through POST streams/{stream}/resync, and the full-sync runs it
//     records in full_sync_runs with their status.
//   - Acknowledged cursors, with the highest sequence sent recorded before
//     each push and on each page served (SentSeq), and ReadBacklog, the
//     cursor, head and oldest unacknowledged entry that FED-05's member
//     status and Grid monitoring (TOPO-05) read; and failed binaries
//     (FED-06 lists and replays them through RetryFetch).
//
// ComposePriority is the engine's dispatch order over each stream kind's
// own priority; a kind without one ranks 0.
//
// # Invariants
//
//   - No metadata transaction spans network I/O: blobs are fetched before
//     the apply transaction, and pushes and pulls run outside one.
//   - Each entry applies in its own transaction with its applied position,
//     read with LockApplied, so a retried or concurrent batch has no second
//     effect and a stopped receiver resumes where its last commit left it.
//     The peer's grant is checked again in that transaction.
//   - A batch that does not start at the expected sequence is refused with
//     it, and the sender resumes from there; a cursor never passes the
//     stream's last entry.
//   - A failed blob fetch records a failed binary and queues its retry in
//     the apply transaction; the position still advances, so later entries
//     apply. A stored digest is available only when its Stat size matches
//     the reference. A mismatch preserves valid bytes and other references,
//     and follows the same pending path as a downloaded size mismatch.
//     Snapshot validation is shared only by equal digest-and-size pairs.
//     Errors reading local blob metadata stop the apply instead of being
//     recorded as failures of peer content. Publish shows only items whose
//     declared size matches validated content, unless a later entry deleted
//     or replaced them. Other sizes retain the shared failure task; matching
//     items commit before the retry returns ErrFetchUnavailable for the rest.
//     Operator replay resets attempts and queues immediate work without
//     retry backoff. Publication rechecks the current Receive grant of at
//     least one candidate source member. A conditional update claims the
//     failed row in the publication transaction; a deletion that wins
//     cancels publication. The row clears only when no item waits. A
//     failed in-flight retry updates only an existing row, never recreates
//     an operator-cancelled task. Obsolete cleanup claims the row and
//     rechecks pending content before committing.
//   - Pruning keeps every entry a subscribed peer has not acknowledged
//     inside the retention window. A peer whose position falls below the
//     pruned floor is flagged and sent only the first entry still held,
//     which it refuses with 409 and answers by asking for what it lacks;
//     the 410 it gets starts its full sync. A push already in flight when
//     the prune flags the peer, and which the peer applies, closes the gap
//     the flag records, so the dispatcher clears that flag.
//   - A snapshot is copied when it is taken, so its pages stay at its
//     sequence while the stream moves on; memory holds one page. Its
//     receiver is flagged on the sender first, so nothing pushed to it
//     while it resynchronises is newer than the snapshot, and the flag
//     clears when it reads the events after the snapshot's sequence.
//   - While a receiver resynchronises a stream, the origin's entries on it
//     apply only through the run (ErrBusy otherwise). Each snapshot page
//     applies in one transaction with the run's position, after its blobs
//     are fetched, so a run stopped by a restart resumes at the next page;
//     the conflict rule decides each item, except that a forced run takes
//     the snapshot's and discards items the snapshot lacks. A request for a
//     stream whose kind is a Selector replaces a run under way with one
//     from a new snapshot, since the sender's selection may have changed.
//
// # References
//
//   - Decision 0021:
//     docs/research/decisions/0021-peer-trust-and-sync-protocol.md
//     ("Ordered outbox", "Wire contract", "Constraints").
//   - Decision 0033: docs/research/decisions/0033-persistent-work-queue.md.
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Full package
//     tree", and "Webhooks and events (P11, P13)".
//   - Plan:
//     docs/implementation/plan.md#p13-peer-trust-and-federated-repositories.
//   - https://github.com/weaveplatform/artifactweave/issues/1928 (PEER-04)
//     and https://github.com/weaveplatform/artifactweave/issues/1929
//     (PEER-05).
//
// # Status
//
// P23 LIFE-02 (#2784): a kind that is Phased has its snapshot walked once for
// each pass, the run applying on each walk the changes the kind gives that
// pass. The peer's page names the snapshot's first page (FirstCursor), the
// run's row its pass; a peer that names none is walked once, and one that
// stops naming it restarts the run in one walk. fullsync_passes_test.go:
// TestUnitFullSyncPasses, TestUnitFullSyncPassesResume,
// TestUnitFullSyncPassesNeedTheFirstCursor and TestUnitFullSyncPassesOfOnePass.
//
// For kinds implementing DeliveryLocker, push preparation and reply
// handling lock the registration in separate transactions. Pulls and
// entry application take the same lock before changing stream state
// (QUA-15, #2476).
//
// Implemented P13 (PEER-04, PEER-05); Pauser, Observe and Wake for the
// repository stream (FED-02); recovery, Forget and priority (FED-04);
// operator retry cancellation and same-stamp pending full-sync repair (FED-06);
// Recipients, Selector and the withheld entry for the access stream (AFED-03).
// P18 (SEC-09) verifies snapshot cursor stream binding at the engine.
//
// REC-04: A peer position identifies its stream and last entry. Foreign positions stop
// event delivery and persist a divergence notice. Only an operator-authorized
// snapshot and its checkpoint receipt clear divergence. The sender checks
// authorization on every reset page and carries the operator's mode to pullers.
// A pruned position beyond the last acknowledgement pauses delivery unless
// the sender can verify it against that peer's retained snapshot checkpoint.
//
// ComposePriority moved here from the module root (DRIFT-03b).
//
// # Testing
//
// The package's tests run two engines over in-memory stores joined by a
// fake remote that calls the other engine directly, with the streamtest
// kind: ordered exactly-once apply through duplicated, retried and gapped
// batches, dropped answers and concurrent appliers; pull mode; blob fetch
// with missing, corrupt and late content; refusals; pruning and its flags.
// test/server/federation runs the same over two runtimes and their real
// routers on SQLite and PostgreSQL.
package sync
