// Package federation owns guarded single-target replication configuration,
// bounded replication drivers, peer trust and federated repository streams.
// Access federation, pfed federations and the remaining Grid operations retain
// their later owners; the JPD view and pfed's follower JPDs are served.
//
// # Role
//
// federation module, module root. Only app imports a module root; other
// modules reach federation through federation/api (decision 0044, dependency
// rules). New constructs configuration and repository-lifetime services without
// reading dependencies, starting workers or making remote requests.
//
// # Inputs
//
// Deps supplies the shared transaction store, current Access authority,
// secret-free repository ownership and canonical remote/proxy configuration.
// OpenPush receives Artifacts' public source API after module assembly and
// exact trusted outbound/TLS policy. It initializes its private policy key.
//
// # Outputs
//
// Configurations manages single push/pull targets, URL-filtered enablement and
// global pause controls. RepositoryLifecycle removes stale targets and runs
// inside Artifacts' guarded create/delete transaction. Configuration does not
// transfer content or publish a run result.
// Pusher supplies resumable transfer after OpenPush; dispatch and scheduling
// retain admission/lease ownership. Close releases the owned target HTTP pool.
// Caller restoration refreshes the original verified credential and current
// permissions under the project guard, and never returns a transaction context.
// Pairing returns the pairing service (core/pairing) over a given signed
// transport, admitting a caller who is an administrator now; RegisterWork
// also runs the periodic pruning of expired pairing nonces
// (PruneNoncesKind, every PruneNoncesInterval) and, once OpenLiveness has
// given it the signed peer client and an interval, the periodic read of
// every paired peer's status (PeerProbeKind), whose interval also sets the
// pairing service's stale window to two of them. Pairing shares the access
// module's token keys (access/api TokenKeys) for access-federation, and,
// once OpenTokenKeySharing has given it the signed peer client,
// RegisterWork re-shares them to every access-federation peer at start and
// after each rotation (ShareTokenKeysKind). Pairing also receives a
// distribution peer's bundle signing keys into the access module's trusted
// keys (access/api TrustedKeys), and TrustedKeyPush (federation/api) sends
// this instance's to an edge through the signed peer client
// OpenTrustedKeyPush gives it (KEY-04). OpenStreams builds the
// stream delivery engine (core/sync) over the signed peer client and,
// given the artifacts module's FederatedItems, registers the repo:<key>
// stream kind (core/federated.Stream) and makes it the store's item feed;
// Streams returns the engine for the peer API's stream and blob
// operations, and RegisterWork then runs its dispatchers, pulls, blob
// retries, sweep and pruning, and the pruning of expired tombstones
// (TombstonePruneKind). Membership changes wake the repository's stream,
// so a member added or enabled again receives at once. Receiving-only members
// suppress local stream production, enforce trust direction and receive an
// authoritative full sync; Operations also reads bounded connection states.
//
// Topology is the JPD and Grid topology read contract (federation/api)
// over core/topology, bound in New, and JPDs its administrator service for
// GET /grid/api/v1/jpds and the /grid/api/v1/topology operations; a peer's
// status uses the pairing service's stale window as OpenLiveness sets it,
// and a topology delete reads the repositories linking it through
// artifacts/api. A topology update gives each federated repository linking
// it the sites as members, through artifacts/api and the membership
// service, in the update's transaction (TOPO-06, #2012). JPDs also reads
// pfed's follower JPDs, which the pairing service adds, moves and removes
// (TOPO-02, #2008), and PlatformFederations serves pfed's federations of
// them (TOPO-03, #2009).
//
// Module.Binaries supplies failed-binary list/replay/delete and task counts
// over the outbox and current pending item stamps (FED-06). The HTTP adapter
// keeps wire types outside core; repoState uses current repository Read.
//
// The root decides none of this. Its files are module.go and module_*.go,
// which construct, open transports, register work kinds and schedule, and
// bind_*.go, which adapt an api contract or a core port to a core service.
// Who may act (core/pairing Administrator, core/replication Authority), a
// repository's lifecycle (core/federated RepositoryLifecycle), what follows a
// topology (core/topology Linking) and the stream dispatch order (core/sync
// ComposePriority) are core's. bind_membership.go converts core/federated's
// RefusalError into the repositories API's 400 and decides nothing else.
//
// # References
//
//   - Context map, federation row, as
//     https://github.com/weaveplatform/artifactweave/issues/958 records it:
//     owns peer trust, outbox delivery, federated repositories, replication,
//     Access federation and topology; phases P11, P13, P14 and P37.
//   - Target layout:
//     docs/research/architecture-options/5-modular-monolith.md, "Full package
//     tree", and "Webhooks and events (P11, P13)".
//   - Decision 0044:
//     docs/research/decisions/0044-modular-monolith-migration.md,
//     "Placeholders" and "Composition and HTTP".
//   - Decision 0021:
//     docs/research/decisions/0021-peer-trust-and-sync-protocol.md.
//   - Decision 0022: docs/research/decisions/0022-federated-repositories.md.
//   - Decision 0025:
//     docs/research/decisions/0025-platform-federation-and-topology.md.
//   - Plan:
//     docs/implementation/plan.md#p11-projects-webhooks-retention-replication,
//     #p13-peer-trust-and-federated-repositories,
//     #p14-platform-federation-and-topology,
//     #p37-advanced-replication-and-interoperability.
//
// # Status
//
// P18 SEC-07 configures stream timestamp admission independently of peer signatures.
//
// REC-04: The stream engine records and logs divergence, then recognizes operator-authorized snapshot adoption.
//
// Implemented in P18 (SEC-06). Push connections receive the runtime’s outbound CRL policy.
//
// REP-01 configuration and REP-02/03 bounded direction drivers are implemented.
// REP-04 binds durable manual/Quartz admission and generation-fenced workers to
// actual transfer checkpoints and path evidence. Public stored-config execute
// answers 202 after durable admission; status uses current read authority and
// scoped evidence. Manual selection/transport overrides are sealed per run; explicit destinations need no saved row and retain independent history. Remaining
// qualification is open. Advanced
// federation remains P13/P14/P37. Both drivers open before the queue starts.
// Pairing is implemented P13 (PEER-02, #1926); stream delivery P13 (PEER-04,
// #1928); federated repository change propagation P13 (FED-02, #1931);
// peer liveness P13 (#1949); access-federation and platform-federation
// pairing with token key sharing P14 (AFED-02, #2004); distribution pairing
// with the edge's report of its role and location, and DistributionPeers,
// P15 (DIST-01, #2084); the edge's refusals of replication and federation,
// and EdgeReport at start, P15 (DIST-02, #2094); the distribution stream
// kind (core/distfed) with its DistributionTransport, registered by
// OpenStreams over the releases module's applier, with the dispatch
// priority composed per stream kind, P15 (DIST-04, #2097). The replication
// before-actions, P17 (HOOK-12, #2267): OpenPush takes the workers' gate and
// a logger in PushOptions, since the workers module is built after this one,
// and hands them to Push.
//
// DRIFT-03b moved the root's rules into core and renamed its files to the
// names a module root may hold.
package federation
