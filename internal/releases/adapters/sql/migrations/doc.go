// Package migrations holds the releases module's migration stream: the SQLite
// and PostgreSQL schema of the tables the module's SQL adapter owns.
//
// # Role
//
// releases module, adapter layer (SQL): the module's stream, seventh in the
// canonical module order, so the migrator in platform/sql/dialect applies it
// after the streams before it and records its migrations under the name
// releases in schema_migrations (decision 0044, "Persistence").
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
//   - A schema change is a new file: a database records the versions it has
//     applied and never runs one again, so a change to an applied file never
//     reaches it. A change takes the next version, or one reserved for it
//     below the highest: the migrator applies every version a database has
//     not recorded, in order, so 0003 (reserved for DIST-03) reaches a
//     database that already applied 0005.
//   - The baselines of the nine streams, applied in the canonical module
//     order, reproduce the committed schema goldens byte for byte
//     (TestAccSchemaGolden, on SQLite and PostgreSQL).
//   - No foreign key leaves the stream (decision 0044, "No cross-module foreign
//     keys"), so the stream migrates up and down on its own.
//   - The stream owns 17 tables, which no other stream creates or
//     references: release_bundles, bundle_artifacts, bundle_audits,
//     bundle_exports, bundle_keeps, bundle_receipts, bundle_retention_config,
//     bundle_staged_artifacts, bundle_staged_manifests, distribution_jobs,
//     distribution_trackers, distribution_maintenance_tokens and, for release
//     bundles v2, release_bundle_v2_versions, release_bundle_v2_files,
//     release_bundle_v2_promotions, release_bundle_v2_promoted_files and
//     release_bundle_v2_deleted.
//   - The release bundle v2 tables keep every time as Unix milliseconds in a
//     column whose name ends _ms, because a promotion is addressed by the
//     millisecond it was created at; no v2 table references a v1 table.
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
// Implemented P9d: the baseline (issue 994). P15: 0002 bundle versions
// (RB-03), 0005 bundle retention (RET-01) and 0003 bundle receipts, the
// edge's staging and receipts (DIST-03, #2095). P24: 0009 the five release
// bundle v2 tables (FND-02, #2834), 0010 the creation time of a version
// file's source (RB-05, #2843) and 0011 what a promotion keeps for its work
// and the marks on a promoted file another promotion took (PRO-01, #2845).
//
// # Testing
//
// The composite store's tests on SQLite and PostgreSQL run every stream:
// TestAccSchemaGolden compares a fresh database with the goldens,
// TestAccMigrationsUpDownUp rolls every stream back and applies it again on
// SQLite, and TestAccStreamsMigrateAlone migrates each stream up and down alone
// in an empty PostgreSQL schema.
package migrations
