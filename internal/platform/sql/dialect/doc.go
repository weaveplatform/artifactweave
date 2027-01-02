// Package dialect is the SQL layer that every SQL store is built on: the
// Dialect that describes what differs between engines, the unit of work that
// a context carries over one *sql.DB, the migrator of the modules' migration
// streams, Store, the handle whose helpers run statements, encode columns,
// page lists and seal secret columns, and the registration through which
// the migrator and key rotation reach every module's stream and sealed
// columns.
//
// # Role
//
// platform layer: the SQL dialect, unit of work, migrator, sealing helpers and
// reseal engine that every module SQL adapter uses. One unit of work spans
// every module store (decision 0044, "Persistence"), so the platform owns it,
// with the dialect layer and the migrator. The SQLite and PostgreSQL drivers,
// platform/sql/sqlite and platform/sql/postgres, each declare a Dialect; the
// module SQL adapters are built over one Store, call its helpers, and register
// in a Module each their migration stream, the columns they seal and their
// hooks. The reseal engine sits beside the keyring because re-sealing opens
// and seals values, and the keyring never leaves the package. The package
// imports only the kernel, for its sentinels and paging, and platform/crypt,
// for the keyring.
//
// # Inputs
//
//   - An open *sql.DB and the engine's Dialect: its placeholder style, its
//     row-lock suffix, its query for a table's columns and its test for a
//     unique violation and for a busy store.
//   - A *crypt.Keyring for the sealed columns, or nil.
//   - Each module's registration, in the canonical module order: its
//     migration stream, the sealed columns its store writes, a hook to run
//     before them and a hook to run after migrating.
//   - Statements written with "?" placeholders, which Rebind converts to $1
//     style for PostgreSQL.
//   - Migration files named NNNN_name.sql, with "-- +up" and "-- +down"
//     sections, in a directory per dialect named like the dialect.
//
// # Outputs
//
//   - Store and New. The unit of work: Tx, ReadTx, AfterCommit and InTx.
//     Statements:
//     Q, Exec, ExecOne, InsertID, Exists, Rows, Wrap and LockClause. Wrap
//     marks a driver error that is no verdict and no ended context as
//     kernel.ErrStore, the store's own failure, and keeps its text
//     (https://github.com/weaveplatform/artifactweave/issues/1470), and as
//     kernel.ErrStoreBusy too when Dialect.IsBusy recognises it. Sealed
//     columns: Seal and Unseal. And DB, Dialect and Close.
//   - Module registration and key rotation: SealedColumn, FirstKey, Module
//     and Reseal, which re-seals the columns the modules register under the
//     keyring's active version.
//   - Statement text: Upsert, InsertIgnore, Insert and Placeholders. Column
//     values: Micros, FromMicros, Millis, FromMillis, ToJSON, MustJSON,
//     FromJSON, RawJSON, FromRaw, NullString and EntBytes. Keyset paging:
//     Keyset, OrderBy, Itoa and LimitOr. Scanning: EntRow, PeersScanner and
//     OpsCols.
//   - The migrator: Migration, LoadMigrations, Migrate, Rollback, Version,
//     Applied, StreamVersion and MustSub. Migrate, Rollback and Version take
//     the module list, and Migrate and Rollback can work on one stream.
//   - ErrTransaction, ErrMigration, ErrNoKeyring, and the migrator's
//     refusals ErrLegacyHistory, ErrUnknownModule and ErrModuleRequired,
//     which wrap ErrMigration.
//
// # Invariants
//
//   - NewWithMiddleware optionally surrounds a root transaction's ordinary
//     work after binding and before finalizers. A configured store refuses a
//     join whose root used another uninstrumented wrapper of its pool, so
//     transaction-wide publication invariants cannot be silently bypassed.
//   - The unit of work is keyed to one *sql.DB. A context carries at most one
//     transaction, and only stores over its pool join it, so every module
//     store is built over the same Store: a store over another pool writes
//     outside the transaction and does not roll back with it.
//   - A nested Tx joins the outer transaction, and an error its function
//     returns fails the outer transaction even when the outer function drops
//     it. platform/tx/memtx commits in that case, as tx.Runner records, so
//     callers return inner errors.
//   - ReadTx on SQLite begins without the write lock, so it runs beside a
//     writer. Writes are refused by the store's helpers and, for a query
//     that writes, by PRAGMA query_only, which is taken back before the
//     connection returns to the pool; a connection that cannot be reset is
//     dropped. On PostgreSQL ReadTx is Tx with the helpers' refusals alone,
//     because its callers hold their state still with a row lock, which a
//     READ ONLY transaction may not take.
//   - AfterCommit runs its functions in order once the transaction has
//     committed, never after a rollback or a failed commit, and at once
//     outside a transaction.
//   - The keyring never leaves the package: stores seal and open values only
//     through Seal and Unseal, which bind each value to its column's purpose
//     and its row (decision 0017), and Reseal re-seals them under the same
//     binding, which it takes from the column's registration.
//   - Every sealed column belongs to exactly one module registration. Reseal
//     reaches only registered columns, so the values of a column left out
//     stay under a retired key and no longer open once that key leaves the
//     configuration. Reseal takes the modules in the canonical module order
//     (decision 0044, "Persistence"), and each module's hook before its
//     columns. TestAccSealedColumnsComplete matches every Seal call in the
//     repository against the registrations, and fails on a purpose
//     registered twice.
//   - A store that embeds *Store gets its methods promoted, and a method the
//     store declares under the same name hides the promoted one without a
//     compile error. So Store exports no method named like an accessor of a
//     composite store (Keys, Items, Repos, ...) other than Tx, ReadTx, AfterCommit
//     and Close, or like a method an embedding store declares, such as
//     Reseal, which is why the layer's Reseal is a function.
//     TestUnitDialectStoreShadowsNoAccessor checks it.
//   - Every SQL adapter keeps the schema conventions of research 15, section
//     4. Times are BIGINT Unix microseconds, NULL for a zero time (Micros),
//     and durations BIGINT milliseconds (Millis): integers compare and sort
//     alike on every engine, which keeps keyset paging exact. Documents are
//     TEXT (ToJSON), so they round-trip byte for byte, and empty values are
//     NULL (NullString, RawJSON, EntBytes). A sealed value has a BLOB (BYTEA)
//     column of its own, never a place inside a document (Seal). Text columns
//     that lists sort by are byte-ordered (COLLATE "C" on PostgreSQL), and a
//     cursor binds the parts of integer columns as integers (Keyset), so a
//     cursor means the same position on every store, the in-memory ones
//     included.
//   - Each module's migrations are recorded in schema_migrations under the
//     module's name, keyed by (module, version), and every stream numbers its
//     versions from 1 on its own. Migrate applies the streams in the order of
//     the module list, the canonical module order (decision 0044,
//     "Persistence"), and Rollback reverts them in the reverse order, so a
//     table is created before any later stream's and dropped after it.
//   - A schema_migrations table without a module column predates the
//     streams. Migrate, Rollback and Version refuse it with ErrLegacyHistory
//     before writing anything, through the dialect's Columns query: there is
//     no upgrade path, and such a database is recreated.
//   - The SQL text the helpers render is observed by the engines, and error
//     and panic texts reach operators and logs, the "sqlcommon:" prefix of
//     the sentinels and panics included. They stay byte-identical, except
//     the migrator's step errors, which name the module because every stream
//     has a 1_baseline.
//
// # References
//
//   - Decision 0004: docs/research/decisions/0004-storage-sql-metadata-and-blobs.md
//     ("Metadata": SQL stores over SQLite and PostgreSQL through one dialect
//     layer, with embedded migrations per dialect).
//   - Decision 0017: docs/research/decisions/0017-sealed-columns-and-master-key.md
//     (sealed columns, with the purpose and the row identity as additional
//     authenticated data).
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md
//     ("Persistence": per-module migration streams in the canonical module
//     order, refused legacy histories, one unit of work for every module
//     store, one *sql.DB with platform/sql/dialect; "Names the migration
//     introduces").
//   - Research 15: docs/research/15-data-model.md, section 4 (the derived
//     storage model and its column conventions).
//   - Target layout: docs/research/architecture-options/5-modular-monolith.md,
//     "Full package tree" (platform/sql/dialect), "Deploy write path" and
//     "Storage and persistence" (its files), "Storage and persistence" (the
//     platform owns the dialect layer, the unit of work and the migrator),
//     "Storage and persistence" (one migration stream per module, recorded by
//     module), "An npm publish request" (Tx opens the unit of work through
//     it), "Package mapping" (the mapping row) and "Placement choices and
//     friction" (the unit of work is platform-level and context-carried).
//   - Plan: docs/implementation/plan.md#p2-stores, task 2, and
//     #p9d-modular-monolith-migration, epic STO
//     (https://github.com/weaveplatform/artifactweave/issues/939).
//   - https://github.com/weaveplatform/artifactweave/issues/992
//   - https://github.com/weaveplatform/artifactweave/issues/993
//   - https://github.com/weaveplatform/artifactweave/issues/994
//
// # Status
//
// Implemented P2: the dialects, the unit of work, the migrator, the store
// handle and its helpers, sealed columns included (pull request 3). In the
// v0.1.0 release InsertIgnore gained the form without a conflict target, for
// the property tables, whose unique indexes differ between the dialects
// (issue 338, pull request 339). Moved here in P9d: the scanner helpers were
// gathered into one file (issue 959, pull request 1122), and the layer leaves
// the SQL stores' shared package for this one, exported for the module SQL
// adapters (issue 992). The reseal engine joins the keyring here, and each
// module registers its sealed columns (issue 993). Each module registers its
// own migration stream, which replaces the global history, and the migrator
// records the streams by module and refuses an older history (issue 994).
// Detached let the request budget charge leave the root middleware (issue
// 2045), until the charge became one statement on the pool (issue 2060),
// which removed it. LoadMigrations keeps a $$-quoted function body whole
// (issue 2060).
//
// # Testing
//
//   - The metadata store's contract suite on SQLite and PostgreSQL
//     (TestAccContractFile, TestAccContractMemory and TestAccContract), the
//     SQL stores' fault tests, TestAccKeyRotation and TestAccMigrationsUpDownUp
//     run every helper through the SQL stores. TestAccSchemaGolden,
//     TestAccLegacyHistoryRefused and TestAccStreamsMigrateAlone run the
//     migrator over the modules' streams on the real engines.
//   - TestUnitWrapMarksTheStoresOwnFailures: a statement the database fails
//     to run is kernel.ErrStore with its text kept; a verdict and an ended
//     context are not.
//   - TestAccTxDroppedInnerErrorFailsOuter covers the nested case that the
//     contract suite leaves out, and TestAccTxJoinsTheTransactionOfItsPool
//     the pool the unit of work is keyed to.
//     TestAccWithoutTxLeavesACommittedTransaction: a context kept past its
//     transaction fails with sql.ErrTxDone, and platformtx.WithoutTx gives
//     it the pool and a new root under the middleware.
//   - readtx_test.go: TestAccReadTxSeesOneStateBesideAWriter,
//     TestAccReadTxRefusesWrites, TestAccReadTxLeavesAWritableConnection,
//     TestAccReadTxJoinsATransaction, TestAccReadTxRunsNoWritingHooks and
//     TestAccReadTxReportsAClosedPool.
//   - TestAccMigratorStopsAtAFailingStep,
//     TestAccMigratorRecordsEachStepInItsTransaction,
//     TestAccMigratorReportsAnUnreadableVersionTable,
//     TestAccMigratorFollowsTheModuleOrder, TestAccMigratorMovesOneStream,
//     TestAccMigratorLeavesOtherModulesAlone and
//     TestAccMigratorRefusesALegacyHistory run the migrator over streams in
//     memory on SQLite, through modernc.org/sqlite, which the test package
//     registers.
//   - TestUnitLoadMigrationsReadsSections and
//     TestUnitLoadMigrationsRejectsMalformedFiles parse migrations from file
//     systems in memory, TestUnitMustSubPanicsOnInvalidDirectory checks
//     MustSub's refusal, TestUnitMigratorChecksItsArguments the refusals
//     that come before the database is touched, and TestUnitAppliedString
//     the form the migrate command prints.
//   - TestUnitTxReportsCommitFailure, TestUnitMigratorReportsDriverFaults,
//     TestUnitMigratorReportsUnreadableMigrations and
//     TestUnitStoreReportsDriverFaults use a database/sql driver whose named
//     steps fail, for the failures SQLite cannot produce on demand.
//   - TestUnitResealNeedsAKeyring, TestAccResealFollowsTheModuleOrder,
//     TestAccResealStopsAtTheFirstError,
//     TestUnitResealReportsAnUnscannableRow,
//     TestAccResealKeepsAValueChangedSinceItsRead and
//     TestAccResealReadsByteKeysAsText run Reseal over tables of their own,
//     for the order, the failures and the concurrent write that
//     TestAccKeyRotation leaves out.
//   - TestUnitSealReportsTheKeyringsRefusal,
//     TestUnitUpsertOfKeyColumnsOnlyDoesNothing and
//     TestAccMustJSONPanicsOnUnencodable cover the rest, and a test file
//     checks at compile time that *Store implements tx.Runner.
package dialect
