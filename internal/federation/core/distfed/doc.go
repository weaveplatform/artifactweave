// Package distfed carries release bundle distribution jobs on the
// "distribution" stream kind of the sync engine (decision 0023,
// "Transfer"; DIST-04): one stream per tracker and edge,
// distribution:<tracker>:<edge>.
//
// # Role
//
// federation module, core layer. It reaches the releases module only
// through releases/api (decision 0044), as accessfed reaches access/api.
//
// # Inputs
//
// The jobs a source opens and fills through Transport, releases/api's
// DistributionTransport: a manifest entry, one artifact entry per file
// whose content travels by SHA-256 through the engine's blob fetch, and a
// complete entry, or an abort; a remote delete's delete entry and complete
// (DIST-06), which carry no content. The entries a source sends an edge, and the
// status entry an edge returns, each from the peer paired for distribution
// that the stream's registration names (model.DistributionJob).
//
// # Outputs
//
// Stream, the stream kind. Each stream is exchanged with exactly one peer:
// the source sends to its edge, which must still report the edge role, and
// receives the edge's status entry; the edge receives from its source and
// sends it the status entry on a stream of the same name. Another
// distribution peer, a peer without the use case and a source sending to a
// peer that is not an edge are refused the stream and its blobs. An edge
// registers a stream at its first entry and applies every entry through
// releases/api's DistributionApplier, which appends the job's status entry
// through Transport once it has one. The source hands each status entry to
// releases/api's StatusSink in the engine's apply transaction, so exactly
// once. A stream is never snapshotted or reconciled.
//
// Priority ranks a stream by its job's priority for the engine's dispatch
// order and work-queue lead; OpenStreams composes it with the repository
// kind's.
//
// Retire (RetireKind, run as often as pruning) ends streams: the edge
// closes its stream once its status entry is acknowledged, the source when
// releases closes it or Cancel does, and a closed stream is forgotten on
// each side once every entry is acknowledged and pruned, with every record
// the outbox keeps of it (#2137). Until then it stays listed, so its blobs
// stay fetchable and pruning reaches its entries. A source's open stream
// whose edge was flagged for a full sync fails its job with GeneralLost
// [I] instead of retrying. An edge's open stream that carries nothing for
// the idle bound (the outbox retention window) fails its unfinished job
// through DistributionApplier.Expire and is forgotten once its status has
// gone unanswered for another bound, and a job the applier keeps without
// its stream is discarded (#2136).
//
// Cancel withdraws the entries the edge has not acknowledged before it
// appends the abort, each kept in its place as a withheld entry (#2144): an
// edge that had not started the job places nothing, and one that had
// discards its staging. The source keeps the closed stream available for
// the edge's status until it arrives or twice the idle bound elapses
// after the last push (#2477).
//
// Diverged reports a source's stream the sync engine marked diverged from
// its edge (REC-04), and Abandon forgets such a stream at once, sending
// nothing, when releases' UNLOCK_STUCK ends its job (DIST-RESET-01). The
// source refuses the edge's entries on such a stream, so a status the
// restored source lags on is not taken by a full sync or re-push (#2580).
//
// # References
//
//   - Decision 0023:
//     docs/research/decisions/0023-release-bundles-and-distribution.md.
//   - Decision 0021:
//     docs/research/decisions/0021-peer-trust-and-sync-protocol.md.
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md.
//   - Plan: docs/implementation/plan.md#p15-release-bundles-v1-and-distribution.
//
// # Status
//
// Delivery and retirement lock the same registration, so a late reply
// cannot recreate a forgotten stream's cursor or identity (QUA-15, #2476).
//
// REC-04: A distribution whose stream diverges is refused. Its per-job streams have no snapshot reconciler.
// Left alone, such a job is lost at the retention window, or after twice
// the idle bound when the edge acknowledged every entry; Transport's
// Diverged and Abandon let an operator end it sooner (DIST-RESET-01,
// #2414).
//
// The stream kind, Transport and Retire implemented (DIST-04, issue #2097);
// a forgotten stream's outbox records deleted (#2137), an abort's
// withdrawal of unacknowledged entries (#2144) and the edge's expiry and
// sweep of lost jobs (#2136).
// Releases' distribution (DIST-05) opens and fills the jobs and supplies
// the StatusSink; without a sink a status entry is logged and skipped. A
// stream is pushed, and edges must receive pushes (decision 0023): an edge
// cannot pull a job whose first entry it has not received, since it does
// not know the stream exists.
//
// # Testing
//
// Unit tests run a source and edges over in-memory stores joined by a fake
// peer API, with a fake applier and sink; test/peers'
// TestAccDistributionStream scenarios run two server processes on SQLite
// and PostgreSQL with the releases module's applier on the edge.
package distfed
