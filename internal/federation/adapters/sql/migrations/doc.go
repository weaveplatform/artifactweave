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
//   - The baselines of the eight streams, applied in the canonical module
//     order, reproduce the committed schema goldens byte for byte
//     (TestAccSchemaGolden, on SQLite and PostgreSQL).
//   - No foreign key leaves the stream (decision 0044, "No cross-module foreign
//     keys"), so the stream migrates up and down on its own.
//   - The stream owns 12 tables, which no other stream creates or references:
//     replications, replication_runs, peers, peer_use_cases, pairing_nonces,
//     federation_members, federation_config_stamps, full_sync_runs,
//     access_federation_targets, platform_federations, topologies and
//     topology_sites.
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
