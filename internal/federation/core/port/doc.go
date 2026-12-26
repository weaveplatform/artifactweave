// Package port declares the federation module's store ports: replications,
// peers and pairing nonces, federated repository membership and full syncs,
// the platform federation records, and Store, the part of the metadata
// store the module uses.
//
// # Role
//
// federation module, core layer, store ports. The module's adapters implement
// ReplicationStore, PeerStore, FederationStore, PlatformStore and Store:
// adapters/sql over the shared SQL unit of work and adapters/inmem over a
// shared memtx.Store, both held to the contract in adapters/storetest. The
// ports take and return the module's core/model values and kernel.Page, and
// join the unit of work of platform/tx: an outbox entry is written in the
// transaction of the change it records (decision 0021), so these stores run
// inside the shared unit of work rather than one of their own. The outbox
// itself, the peers' cursors and the instance identity are platform ports
// (platform/outbox and platform/instance).
//
// # Inputs
//
//   - Replications and their runs, peers, pairing nonces, members, full-sync
//     runs, Access Federation targets, platform federations and topologies to
//     store; keys, ids and instance ids to look up; a PeerFilter or a
//     kernel.Page to narrow a listing.
//   - The context of the caller's transaction, which every call joins.
//
// # Outputs
//
//   - ReplicationStore: Put, Get, ForRepo, List, Delete and DeleteForRepo;
//     PutRun and LastRun.
//   - PushProgressStore: immutable logical run/intent creation, exact-lifetime
//     reads, monotonic version CAS and bounded pending-item recovery. Private
//     execution evidence survives target deletion and queue completion.
//   - PullProgressStore: exact owning-source/caller bindings, immutable selected
//     intents, actual cache/removal receipts and bounded pending-item recovery.
//     Progress survives interruption and target removal; it grants no authority.
//   - PushConnections/PushConnection: local current connection resolution and
//     authenticated destination inspection, upload, properties, bounded files
//     and exact file deletion. Network calls never join a metadata transaction.
//     PushTargetFailure retains only closed permanent refusal reason codes.
//   - PeerStore: Put, Get, List and Delete; SetProtocolVersion, which
//     records the major protocol version a verified peer last sent; AddNonce,
//     RedeemNonce and PruneNonces.
//   - RequestNonceStore: the peer transport's replay cache. Remember keeps a
//     signature nonce's hash until it expires and refuses one still live
//     with kernel.ErrConflict, atomically, so of two requests racing with
//     one nonce exactly one is admitted; Prune drops expired hashes. It is a
//     table, so a replay is refused across a restart and across nodes that
//     share the database.
//   - FederationStore: SetMembers, Members, MembersWithPeer and
//     MemberRepositories; ConfigStamp and its compare-and-set
//     ReplaceConfigStamp (decision 0022, "Configuration order");
//     CreateFullSync, FullSync, UpdateFullSync and FullSyncs.
//   - PlatformStore: PutAccessTarget, AccessTarget, AccessTargets and
//     DeleteAccessTarget; PutFederation (a federation name is unique),
//     Federation, Federations and DeleteFederation; PutTopology, Topology, Topologies and DeleteTopology.
//   - PeerFilter.
//   - Store: shared transactions, Replications, PushProgress, PullProgress, Peers,
//     RequestNonces, Federation and Platform. ConfigurationStore remains independent of execution.
//
// # Invariants
//
//   - Errors are the kernel's sentinels, wrapped: kernel.ErrNotFound for a
//     missing record; kernel.ErrConflict for a nonce hash that exists, two
//     members that name one peer or two sites that share a name; and
//     kernel.ErrInvalid for a replication without a key or a member not yet
//     resolved to a peer.
//   - RedeemNonce redeems a nonce once: an unknown or expired nonce is
//     kernel.ErrNotFound and a redeemed one kernel.ErrConflict, so a pairing
//     token completes one pairing.
//   - A replication's password is sealed at rest (decision 0017).
//
// # References
//
//   - Decision 0021: docs/research/decisions/0021-peer-trust-and-sync-protocol.md.
//   - Decision 0022: docs/research/decisions/0022-federated-repositories.md.
//   - Decision 0025: docs/research/decisions/0025-platform-federation-and-topology.md.
//   - Decision 0017: docs/research/decisions/0017-sealed-columns-and-master-key.md.
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md
//     ("Persistence" and "Names the migration introduces", which lists
//     Store).
//   - Research 15: docs/research/15-data-model.md, lines 689 and 690, 701 and
//     702, 707 and 708, and 719 to 721 (the tables behind these ports).
//   - Target layout: docs/research/architecture-options/5-modular-monolith.md,
//     "Full package tree" (a storage skeleton holds core/port/store.go and its
//     store adapters), "Full package tree" (the federation module's
//     core/port), "Storage and persistence" (each module owns its store ports)
//     and "Package mapping" (the metadata store split into each module's
//     core/port/store.go).
//   - Plan: docs/implementation/plan.md#p2-stores, task 1,
//     #p11-projects-webhooks-retention-replication,
//     #p13-peer-trust-and-federated-repositories,
//     #p14-platform-federation-and-topology and
//     #p9d-modular-monolith-migration, epic STO
//     (https://github.com/weaveplatform/artifactweave/issues/939).
//   - https://github.com/weaveplatform/artifactweave/issues/1053
//
// # Status
//
// DistributionStreamStore.Lock lets delivery and retirement lock the
// registration before accessing its cursor (QUA-15, #2476).
//
// Implemented P2: ReplicationStore, PeerStore, FederationStore and
// PlatformStore, with the metadata store's in-memory, SQLite and PostgreSQL
// stores (pull request 3). Moved here in P9d, where Store is declared. The
// services that call the ports arrive with P11 (replication), P13 (peer trust
// and federated repositories) and P14 (platform federation and topology).
// P11 adds ConfigurationStore, durable PushProgressStore and the separate
// current-policy PushConnections network boundary. P14 AFED-03 adds the
// access target pause and resume, the access sources and the held identity
// changes to PlatformStore. P15 DIST-01 (#2084) adds
// PeerStore.SetDistributionSite.
// REC-04 adds SnapshotFor to look up a retained checkpoint by receiver and stream.
//
// # Testing
//
// Closed target-failure classifications have unit tests. The metadata store's
// Replications, Peers, PairingNonces, FederationMembers,
// FullSyncs, AccessTargets, PlatformFederations and Topologies contract
// subtests run the ports on its in-memory, SQLite and PostgreSQL stores,
// and compile-time assertions in the in-memory and SQL stores' tests show
// that both satisfy Store.
// PushProgress contract tests additionally prove exact bindings, monotonic CAS,
// bounded pending recovery, rollback and retention across target deletion.
package port
