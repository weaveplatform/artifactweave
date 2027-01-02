// Package sql is the SQL implementation of the federation module's stores:
// replications with their sealed passwords, public runs and private push
// progress, peers and
// pairing nonces, federated repository members and full syncs, Access
// Federation targets, platform federations and topologies, with the
// module's registration with the SQL layer.
//
// # Role
//
// federation module, adapter layer (SQL). Store implements the module's
// port.Store (port.ReplicationStore, port.PushProgressStore, port.PeerStore, port.FederationStore
// and port.PlatformStore over the shared unit of work) over a shared
// dialect.Store, on SQLite and PostgreSQL alike. Module registers the
// federation stream (adapters/sql/migrations) and the sealed column
// replications.password, sixth in the canonical module order. The composite
// SQL store in app/adapters/sql builds one Store over its own dialect
// store, delegates Replications, PushProgress, Peers, Federation and Platform to it and
// names Module in its module list. The package imports the standard
// library, the kernel, the platform, the module's core and its stream only,
// and retention/api, whose run statuses a full sync records; through the
// model, artifacts/api/repo.
//
// # Inputs
//
//   - New: a *dialect.Store over a database that holds the federation
//     stream's tables.
//   - The port's calls, with the context of the caller's transaction, if
//     there is one.
//
// # Outputs
//
// Replication configuration keeps an optional private schedule-author reference
// in JSON, as push execution already does. The reference contains no credential
// value or cached administrator decision and is excluded from public models.
// Upgrading an existing target preserves its sealed password and leaves this
// author absent; migration cannot reconstruct verified scheduling authority.
//
//   - Store, from New, with Replications, PushProgress, Peers, Federation and Platform,
//     and the dialect store's Tx, AfterCommit and Close.
//   - Module: the name federation, the stream migrations.FS and the sealed
//     column replications.password.
//
// # Invariants
//
//   - Store is built over the shared *dialect.Store, so every call joins
//     the unit of work that the caller's context carries, whichever
//     module's store began it (decision 0044, "Persistence"). That is what
//     lets a federation change and the outbox entry that records it commit
//     together (decision 0021).
//   - Private push runs retain immutable provenance independently of target
//     settings and queue rows. Progress changes require an enclosing transaction
//     and a matching version; a failed write cannot advance traversal or evidence.
//   - Every column the store seals is in Module: replications.password,
//     with the purpose "replications.password" and the replication's key as
//     the row id, so key rotation re-seals it (decision 0017). Neither ever
//     changes: both are authenticated with every value.
//   - The SQL text, the table names and the error texts are those the
//     metadata store's SQL store used before the module owned them.
//   - A pull's Item, Items and NextPending, a push's Item and Items, and an
//     execution's Effect
//     only read, so they run in a read transaction (dialect.Store.ReadTx):
//     on SQLite they return one state without waiting for the writer, and
//     in a caller's transaction they join it and see its changes
//     (https://github.com/weaveplatform/artifactweave/issues/2913).
//
// # References
//
//   - Decision 0021: docs/research/decisions/0021-peer-trust-and-sync-protocol.md.
//   - Decision 0022: docs/research/decisions/0022-federated-repositories.md.
//   - Decision 0025: docs/research/decisions/0025-platform-federation-and-topology.md.
//   - Decision 0017: docs/research/decisions/0017-sealed-columns-and-master-key.md.
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md
//     ("Persistence": one dialect.Module per module in the canonical order;
//     "Names the migration introduces", which lists Store, New and Module).
//   - Target layout: docs/research/architecture-options/5-modular-monolith.md,
//     "Full package tree" (the federation adapters), "Storage and persistence"
//     (the federation SQL adapter) and "Storage and persistence" (RunModule).
//   - Plan: docs/implementation/plan.md#p2-stores,
//     #p11-projects-webhooks-retention-replication,
//     #p13-peer-trust-and-federated-repositories,
//     #p14-platform-federation-and-topology and
//     #p9d-modular-monolith-migration, epic STO
//     (https://github.com/weaveplatform/artifactweave/issues/939).
//   - https://github.com/weaveplatform/artifactweave/issues/1059
//
// # Status
//
// P23 LIFE-02 (#2784): keep_evidence on item stamps and snapshot entries and
// snapshot_pass on full sync runs (migration 0028).
//
// #2711: federation_config_stamps holds each federated repository's
// configuration stamp (migration 0027). ReplaceConfigStamp is a guarded
// UPDATE, or an INSERT that does nothing when a row appeared, because the
// unit of work runs at read committed on PostgreSQL. PrepareClone keeps
// the table: a clone keeps its repositories and their place in the order.
//
// DistributionStreamStore.Lock holds the registration row for update on
// PostgreSQL. SQLite serialises writers (QUA-15, #2476).
//
// REC-04: Stored snapshot pages share their stream identity, entry checkpoint
// and authorized receipt. SnapshotFor reads them by receiver and stream.
//
// Implemented P2: the replication store with its sealed passwords, and the
// peer, federation and platform federation stores, as the metadata store's
// (pull request 3). Moved here in P9d, which added Store, New and Module. The
// services that call them arrive with P11 (replication), P13 (peer trust and
// federated repositories) and P14 (platform federation and topology).
// P15 DIST-01 (#2084) adds SetDistributionSite over the existing peer
// columns, with no migration.
//
// P37 CLONE-01 (#2395): PrepareClone discards the peers, pairings, nonces,
// members, full-sync runs, resync flags, snapshots, cleanup intents, Access
// Federation, platform federations, topologies and distribution streams, and
// disables every replication with its schedule, naming each.
//
// # Testing
//
//   - clone_test.go: TestAccPrepareClone (every peer table is emptied and
//     each enabled replication is disabled and named, its schedule switched
//     off) and TestAccPrepareCloneFails, on SQLite and PostgreSQL.
//   - reads_test.go: TestAccReplicationReadsBesideTheWriter holds the read
//     transactions to their rule
//     through sqltest.RunReads.
//   - sql_test.go: TestAccContract runs the federation contract
//     (adapters/storetest.Run) on SQLite in memory and in a file through
//     sqltest.RunModule, explicitly including PostgreSQL for the competing
//     progress compare-and-swap contract. The composite store also runs the
//     shared cases on PostgreSQL.
//   - push_test.go: TestAccPushProgressReopen closes and reopens a file database
//     before replaying the same run and intent; TestAccPushProgressWriteFaults
//     injects failed writes and checks that progress remains unchanged.
//   - replication_test.go: TestAccReplicationsFaults (a fault injected after
//     a successful statement fails the write), TestAccReplicationsSealed (a
//     sealed password refuses a read without the keyring, and one written
//     without a keyring reads back) and TestAccReplicationsUnmigrated (every
//     call reports the driver's error on a database without the schema).
package sql
