// Package migrations holds the access module's migration stream: the SQLite and
// PostgreSQL schema of the tables the module's SQL adapter owns.
//
// # Role
//
// access module, adapter layer (SQL): the module's stream, third in the
// canonical module order, so the migrator in platform/sql/dialect applies it
// after the streams before it and records its migrations under the name access
// in schema_migrations (decision 0044, "Persistence").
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
//   - The migrations of the nine streams, applied in the canonical module
//     order, reproduce the committed schema goldens byte for byte
//     (TestAccSchemaGolden, on SQLite and PostgreSQL).
//   - No foreign key leaves the stream (decision 0044, "No cross-module foreign
//     keys"), so the stream migrates up and down on its own.
//   - The stream owns 28 tables, which no other stream creates or references:
//     users, user_groups, group_members, permissions, permission_grants,
//     permission_targets, tokens, keypairs, certificates, trusted_keys,
//     signing_keys, bundle_signing_keys, projects, roles, environments,
//     project_members, project_repositories, project_repository_shares,
//     project_storage, api_restriction_audit, api_restrictions,
//     project_authority_guard, identity_origins, external_memberships,
//     external_subjects, user_mfa, lifecycles and lifecycle_stages.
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
// Implemented P9d: the baseline (issue 994).
// P11 adds project/policy/share authority and the short-transaction snapshot
// guard; project-aware repository retrieval remains owned by issue 487.
// P15 KEY-02 (#2085) adds 0009_bundle_signing_keys.sql: the release bundle
// signing keys' own table, and signing_keys loses its unused is_default.
// P24 STG-01 (#2836) adds 0016_stage_categories.sql: an environment's stage
// category and its two times.
// P24 STG-02 (#2837) adds 0017_lifecycles.sql: the promote stages of each
// project's lifecycle, and which lifecycles were ever set.
// P19 (#2880) adds 0018_user_external_id.sql: the identifier a SCIM client
// gives a user.
//
// # Testing
//
// The composite store's tests on SQLite and PostgreSQL run every stream:
// TestAccSchemaGolden compares a fresh database with the goldens,
// TestAccMigrationsUpDownUp rolls every stream back and applies it again on
// SQLite, and TestAccStreamsMigrateAlone migrates each stream up and down alone
// in an empty PostgreSQL schema.
package migrations
