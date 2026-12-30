// Package migrations holds the federation module's migration stream: the SQLite
// and PostgreSQL schema of the tables the module's SQL adapter owns.
//
// # Role
//
// federation module, adapter layer (SQL): the module's stream, sixth in the
// canonical module order, so the migrator in platform/sql/dialect applies it
// after the streams before it and records its migrations under the name
// federation in schema_migrations (decision 0044, "Persistence").
//
// # Inputs
//
// None: the migration files are embedded at build time.
//
// # Outputs
//
//   - FS: a directory per dialect, sqlite and postgres, named like the dialect,
//     of NNNN_name.sql files with "-- +up" and "-- +down" sections. The stream
//     starts at 0001_baseline.sql.
//
// # Invariants
//
//   - The stream's versions only grow. A schema change is a new file with the
//     next version: a database records the versions it has applied and never
//     runs one again, so a change to an applied file never reaches it.
//   - The baselines of the nine streams, applied in the canonical module
//     order, reproduce the committed schema goldens byte for byte
//     (TestAccSchemaGolden, on SQLite and PostgreSQL).
//   - No foreign key leaves the stream (decision 0044, "No cross-module foreign
//     keys"), so the stream migrates up and down on its own.
//   - The stream owns 29 tables, which no other stream creates or references.
//     The baseline creates 11: replications, replication_runs, peers,
//     peer_use_cases, pairing_nonces, federation_members, full_sync_runs,
//     access_federation_targets, platform_federations, topologies and
//     topology_sites. Later migrations add 18: replication_push_runs and
//     replication_push_items (0003), replication_pull_runs and
//     replication_pull_items (0004), replication_executions (0006),
//     replication_execution_effects and replication_execution_effect_paths
//     (0007), replication_execution_options (0008), peer_request_nonces
//     (0010), stream_resyncs (0012), stream_snapshots and
//     stream_snapshot_entries (0014), federation_item_stamps (0015),
//     federated_cleanup_intents (0018), access_federation_sources and
//     access_federation_held (0019), distribution_streams (0023) and
//     federation_config_stamps (0027). Both stores create the same 29, and
//     no migration drops one on the way up. A migration that adds a table
//     adds it here.
//
// # References
//
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md
//     ("Persistence": per-module migration streams in the canonical module
//     order, no cross-module foreign keys).
//   - Decision 0004:
//     docs/research/decisions/0004-storage-sql-metadata-and-blobs.md (embedded
//     migrations per dialect).
//   - Research 15: docs/research/15-data-model.md, section 4 (the storage
//     model).
//   - Target layout: docs/research/architecture-options/5-modular-monolith.md,
//     "Storage and persistence" (one stream per module, recorded by module,
//     platform first; no foreign key crosses a module boundary) and "Full
//     package tree" and "Storage and persistence"
//     (migrations/{sqlite,postgres} under adapters/sql).
//   - https://github.com/weaveplatform/artifactweave/issues/994
//
// # Status
//
// LIFE-02 (#2784): Migration 0028 adds keep_evidence to federation_item_stamps
// and stream_snapshot_entries, a removal's mark that the evidence about the
// item stayed, and snapshot_pass to full_sync_runs, the walk of the snapshot
// a run's cursor belongs to.
//
// #2711: Migration 0027 adds federation_config_stamps, the counter and
// origin that order a federated repository's configurations (decision 0022,
// "Configuration order").
//
// REC-04: Migration 0025 records the stream identity, checkpoint entry id and reset receipt on snapshots.
//
// Implemented P9d: the baseline (issue 994).
//
// # Testing
//
// The composite store's tests on SQLite and PostgreSQL run every stream:
// TestAccSchemaGolden compares a fresh database with the goldens,
// TestAccMigrationsUpDownUp rolls every stream back and applies it again on
// SQLite, and TestAccStreamsMigrateAlone migrates each stream up and down alone
// in an empty PostgreSQL schema.
package migrations
