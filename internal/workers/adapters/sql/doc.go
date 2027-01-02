// Package sql is the SQL implementation of the workers module's stores:
// worker definitions with their properties, their state, their sealed
// secrets and their executions, with the module's registration with the SQL
// layer.
//
// # Role
//
// workers module, adapter layer (SQL). Store implements the module's
// port.Store (port.WorkerStore over the shared unit of work) over a shared
// dialect.Store, on SQLite and PostgreSQL alike. Module registers the
// workers stream (adapters/sql/migrations) and the sealed columns
// worker_secrets.value and worker_chain_secrets.value, eighth in the canonical module order. The composite
// SQL store in app/adapters/sql builds one Store over its own dialect
// store, delegates Workers to it and names Module in its module list. The
// package imports the standard library, the kernel, the platform, the
// module's core and its stream only, and artifacts/api/repo, which the
// workers model's filter names.
//
// # Inputs
//
//   - New: a *dialect.Store over a database that holds the workers stream's
//     tables.
//   - The port's calls, with the context of the caller's transaction, if
//     there is one.
//
// # Outputs
//
//   - Store, from New, with Workers, and the dialect store's Tx,
//     AfterCommit and Close.
//   - Module: the name workers, the stream migrations.FS and the sealed
//     columns worker_secrets.value and worker_chain_secrets.value.
//
// # Invariants
//
//   - Store is built over the shared *dialect.Store, so every call joins
//     the unit of work that the caller's context carries, whichever
//     module's store began it (decision 0044, "Persistence").
//   - Every column the store seals is in Module: worker_secrets.value, with
//     the purpose "worker_secrets.value" and the row id "<worker>/<name>",
//     and worker_chain_secrets.value, with the purpose
//     "worker_chain_secrets.value" and the row id "<chain>/<name>", so key
//     rotation re-seals them (decision 0017). None ever changes: each is
//     authenticated with every value.
//   - The per-worker limits on state are the caller's to apply
//     (model.ValidateWorkerState); the store keeps what it is given.
//   - The SQL text, the table names and the error texts are those the
//     metadata store's SQL store used before the module owned them.
//   - filter_doc is the adapter's own document, not a wire shape: it keeps
//     whether artifactFilterCriteria was sent, nil and empty lists apart,
//     the any* switches only when set, and the schedule. Migration 0002 adds
//     the creator and version columns and worker_properties, whose rows a
//     worker's Create and Update replace in the same transaction.
//   - The workers' Get, List and Properties, and Chain, Chains and ChainSecrets,
//     only read, so they run in a read transaction (dialect.Store.ReadTx):
//     on SQLite they return one state without waiting for the writer, and
//     in a caller's transaction they join it and see its changes
//     (https://github.com/weaveplatform/artifactweave/issues/2913).
//
// # References
//
//   - Decision 0026: docs/research/decisions/0026-workers-runtime.md.
//   - Decision 0017: docs/research/decisions/0017-sealed-columns-and-master-key.md.
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md
//     ("Persistence": one dialect.Module per module in the canonical order;
//     "Names the migration introduces", which lists Store, New and Module).
//   - Target layout: docs/research/architecture-options/5-modular-monolith.md,
//     "Workers (P17), a roadmap domain end to end" (the workers adapters),
//     "Storage and persistence" (the workers SQL adapter) and "Storage and
//     persistence" (RunModule).
//   - Plan: docs/implementation/plan.md#p2-stores, #p17-workers and
//     #p9d-modular-monolith-migration, epic STO
//     (https://github.com/weaveplatform/artifactweave/issues/939).
//   - https://github.com/weaveplatform/artifactweave/issues/1058
//
// # Status
//
// Implemented P2: the worker store with its sealed secrets, as the metadata
// store's (pull request 3). Moved here in P9d, which added Store, New and
// Module. P17 API-03 (#2249) added migration 0002 with the properties, the
// creator and the version, and is its first caller. EXE-01 (#2253) added
// migration 0003 with the execution record's columns and the back-off,
// whose failures are counted under a row lock in one transaction. #2311
// added migration 0004 with the Chains, whose members join and leave under
// the chain's row lock and whose updates check a revision. SEC-13 (#2410)
// seals retained replay inputs with the storage keyring and lists history
// metadata without fetching input, result or console content.
//
// P37 CLONE-01 (#2395): PrepareClone disables the enabled scheduled and
// after-action workers, naming each; the next start's schedule reconcile then
// switches their schedules off.
//
// # Testing
//
//   - clone_test.go: TestAccPrepareClone (scheduled and after-action workers
//     are disabled and named, before-action and generic ones stay enabled)
//     on SQLite and PostgreSQL, and TestAccPrepareCloneFails.
//   - reads_test.go: TestAccReadsBesideTheWriter holds the read transactions to their rule
//     through sqltest.RunReads.
//   - sql_test.go: TestAccContract runs the workers contract
//     (adapters/storetest.Run) on SQLite in memory and in a file through
//     sqltest.RunModule. The metadata store's contract runs the same cases
//     on PostgreSQL.
//   - workers_test.go: TestAccWorkersClosedDatabase (every call fails on a
//     closed pool), TestAccWorkersCorruptRows (a corrupt document, a
//     duration that is not a number and a secret sealed for another row
//     fail to read), TestAccWorkersFailingStatements (a state, secret,
//     property or execution write fails when its INSERT does, and a create
//     whose properties fail keeps no row), TestAccWorkersPropertiesUnreadable
//     and TestAccWorkerSecretsSealedAtRest (the stored value holds no
//     plaintext, and the sealed-column registration is unchanged).
package sql
