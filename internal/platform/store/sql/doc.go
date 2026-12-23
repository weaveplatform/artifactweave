// Package sql is the SQL implementation of the stores the platform owns: the
// persistent work queue, leases, settings, configuration documents, this
// instance's identity, the federation outbox, upload sessions, API replays
// and request budgets, with the platform's registration with the SQL layer.
//
// # Role
//
// platform layer, adapter. Store implements the platform's ports
// (work.WorkQueue, work.LeaseStore, settings.SettingsStore,
// configdoc.ConfigStore, instance.InstanceStore, outbox.OutboxStore, outbox.EventStore,
// session.UploadStore, idempotency.ReplayStore and
// apilimit.RequestBudgetStore) over a shared dialect.Store, on SQLite and
// PostgreSQL alike, so it serves every table of the platform stream. Module
// registers the platform stream (platform/store/sql/migrations) and the
// platform's sealed columns, first in the canonical module order. The
// composite SQL store in app/adapters/sql builds one Store over its own
// dialect store, delegates its ten platform accessors to it, registers the
// layout fence as a watch and names Module first in its module list. The
// package imports the standard library, the kernel and platform packages
// only: the ports, the dialect layer and the stream.
//
// # Inputs
//
//   - New: a *dialect.Store over a database that holds the platform
//     stream's tables, and the configdoc.Watch values its config store
//     calls.
//   - The ports' calls, with the context of the caller's transaction, if
//     there is one.
//
// # Outputs
//
//   - Store, from New, with Settings, Leases, WorkQueue, Configs, Instance,
//     Outbox, Events, Uploads, Replays and RequestBudgets, and the dialect store's
//     Tx, AfterCommit and Close.
//   - Module: the name platform, the stream migrations.FS and the sealed
//     columns config_secrets.value and instance.private_key.
//
// # Invariants
//
//   - Store is built over the shared *dialect.Store, so every call joins
//     the unit of work that the caller's context carries, whichever
//     module's store began it (decision 0044, "Persistence"): an outbox
//     entry commits with the change it records, and a replay receipt with
//     its effect. The request budgets are the exception: a charge is its
//     own unit of work.
//
//   - The config store runs the watches of a document's kind inside the
//     write's transaction, in the order given: after a Put that creates the
//     document or changes its Document bytes, and after every successful
//     Delete. A watch's error rolls the write back. A Put reads the document
//     it replaces only when a watch is registered for the kind.
//
//   - Every column the stores seal is in Module, with the purpose and row id
//     its store seals with, so key rotation re-seals all of them (decision
//     0017). Neither ever changes: both are authenticated with every value.
//     The outbox, upload, replay and request budget tables seal nothing.
//
//   - An append draws its sequence number by updating its stream's row of
//     outbox_sequences, whose lock holds until commit, so concurrent
//     appenders never share a number and a rolled-back append gives its
//     number back (decision 0021).
//
//   - On SQLite, which one process opens (decision 0004), the request
//     budgets are apilimit.ProcessBudgets, counters in this process's memory,
//     and its 0005 migration drops their tables: a charge per request took
//     the one writer and starved it under load (issue 2045). On PostgreSQL,
//     which replicas share, a charge is one call of the function
//     request_budget_take, which the stream's 0006 migration creates, on the
//     pool: its own implicit transaction, outside the root middleware's
//     project authority guard. The function locks the charged counters in
//     key order, checks and charges all or none, and locks the one row of
//     request_budget_capacity, which counts the counters, last and only when
//     it creates or prunes one. It commits without waiting for the WAL flush
//     (issue 2060).
//
//   - The SQL text, the table names and the error texts are those the
//     metadata store's SQL store used before the platform owned them.
//
//   - Module events use the existing outbox sequence allocator. Independent
//     consumer positions fence acknowledgements and protect the retained prefix
//     during pruning; raw peer pruning cannot bypass that reserved stream.
//
// # References
//
//   - Decision 0009: docs/research/decisions/0009-configuration-as-code.md
//     (configuration documents, the persisted form of the descriptor).
//   - Decision 0017: docs/research/decisions/0017-sealed-columns-and-master-key.md.
//   - Decision 0021: docs/research/decisions/0021-peer-trust-and-sync-protocol.md
//     (the instance identity and the ordered outbox).
//   - Decision 0027: docs/research/decisions/0027-cloud-blob-backends.md
//     (upload sessions in the uploads table).
//   - Decision 0033: docs/research/decisions/0033-persistent-work-queue.md.
//   - Decision 0043: docs/research/decisions/0043-api-reliability.md
//     (API replays and request budgets).
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md
//     ("Persistence": the platform's adapters in platform/store; "Names the
//     migration introduces", which lists Module).
//   - Target layout: docs/research/architecture-options/5-modular-monolith.md,
//     "Storage and persistence" (platform/sql with the platform stream, which
//     holds the outbox, and platform/work).
//   - Plan: docs/implementation/plan.md#p2-stores, #p7-npm-go-maven-locals
//     and #p9d-modular-monolith-migration, epic STO
//     (https://github.com/weaveplatform/artifactweave/issues/939).
//   - https://github.com/weaveplatform/artifactweave/issues/1056
//   - https://github.com/weaveplatform/artifactweave/issues/1057
//
// # Status
//
// Implemented P2: the settings, lease, configuration document, instance,
// outbox and upload stores, with their sealed secrets and key, as the
// metadata store's (pull request 3). P7: the persistent work queue (issue
// 297, pull request 299). P9: layout writes fence the remote repositories
// that use the layout (pull request 680). P9c: the replay and request budget
// stores (issue 890, pull request 905). Moved here in P9d, which added Store,
// New and Module, with the watches in place of the layout fence.
//
// Issue 2045 moves SQLite's request budgets into process memory and takes
// PostgreSQL's out of the root middleware. Issue 2060 charges PostgreSQL's in
// one statement that locks only the charged counters, in place of a
// transaction under one guard row.
//
// P11 EVT-01 adds module-event consumers, compare-and-advance acknowledgements
// and a retained floor, without changing peer cursors or applied markers.
//
// REC-04: Migration 0007 stores stream and entry ids, divergent positions, pending
// notices, reset modes and snapshot receipts. Cursor updates change only the fields
// owned by each operation.
//
// P37 CLONE-01 (#2395): migration 0008 adds instance.cloned_from and
// cloned_at. PrepareClone moves the module event stream, its consumers and
// their dispatch work to the clone's origin and discards every peer stream
// with its cursors, applied positions and failed fetches, and the work kinds
// it is given; LeasedWork lists the work items a running process holds.
//
// # Testing
//
//   - clone_test.go: TestAccPrepareClone (the consumer keeps its position
//     under the new origin, the dispatch work follows it and only the named
//     work kinds go), TestAccPrepareCloneFails (a failing statement at each
//     step stops the hook) and TestAccLeasedWork, on SQLite and PostgreSQL.
//   - sql_test.go: TestAccContract runs the platform contract
//     (platform/store/storetest.Run, the watch cases included) on SQLite in
//     memory and in a file through sqltest.RunModule. The metadata store's
//     contract runs the same cases but the watch cases on PostgreSQL.
//   - work_test.go: the work queue's driver failures, on a closed database
//     and with a trigger that fails every update.
//   - operations_test.go: TestAccPlatformFaults (a fault injected after a
//     successful statement fails the settings, lease and config write or
//     read), TestAccPlatformSealed (the config secrets refuse a read
//     without the keyring) and TestAccPlatformUnmigrated (every settings,
//     lease and config call reports the driver's error on a database
//     without the schema).
//
// The metadata store's SQLite and PostgreSQL packages run
// TestAccReplayProcessCrash and TestAccKeyedReplayProcessCrash, which kill a
// process inside a replay's transaction, the second under the shared replay
// of keyed operations, and find neither its effect nor its receipt, through
// the platform Store; the PostgreSQL package's
// TestAccReplayPruneDoesNotDeleteRenewal keeps a renewed receipt that a
// concurrent prune had selected.
package sql
