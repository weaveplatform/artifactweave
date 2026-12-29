// Package migrations holds the evidence module's migration stream: the SQLite
// and PostgreSQL schema of the tables the module's SQL adapter owns.
//
// # Role
//
// evidence module, adapter layer (SQL): the module's stream, ninth in the
// canonical module order, so the migrator in platform/sql/dialect applies it
// after the streams before it and records its migrations under the name
// evidence in schema_migrations (decision 0044, "Persistence").
//
// # Inputs
//
// None: the migration files are embedded at build time.
//
// # Outputs
//
//   - FS: a directory per dialect, sqlite and postgres, named like the dialect,
//     of NNNN_name.sql files with "-- +up" and "-- +down" sections. The stream
//     starts at 0001_evidence.sql; 0002_evidence_search.sql adds what a
//     search filters and orders by.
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
//     keys"), so the stream migrates up and down on its own. A record names
//     its subject's repository and is not tied to it: the record outlives
//     the repository, and the reader hides it.
//   - The stream owns 3 tables, which no other stream creates or references:
//     evidence_records, evidence_verdicts and evidence_attachments.
//   - A verdict is a row of its own, so no statement that updates a record
//     can change what was decided about its signature (P23 ruling 64).
//   - No column is sealed: nothing a record holds is a secret (decision
//     0017).
//   - subject_folder and subject_file are the subject path's folder and
//     file name, so a search by either is an equality an index meets. 0002
//     fills them for the records already stored with what the store
//     writes for a new one (port.SubjectFolder, port.SubjectFile); the two
//     must change together.
//
// # References
//
//   - Decision 0044: docs/research/decisions/0044-modular-monolith-migration.md
//     ("Persistence": per-module migration streams in the canonical module
//     order, no cross-module foreign keys).
//   - Decision 0004:
//     docs/research/decisions/0004-storage-sql-metadata-and-blobs.md (embedded
//     migrations per dialect).
//   - Research 15: docs/research/15-data-model.md (the storage model).
//   - Research 46: docs/research/46-evidence.md.
//   - Target layout: docs/research/architecture-options/5-modular-monolith.md,
//     "Adding a new business domain: Evidence (P23)".
//   - https://github.com/weaveplatform/artifactweave/issues/2762
//
// # Status
//
// Implemented P23: the baseline, 0001 (FND-02, #2762); 0002, the subject's
// folder and file name and the indexes of a search (EVD-04, #2772).
//
// # Testing
//
// The composite store's tests on SQLite and PostgreSQL run every stream:
// TestAccSchemaGolden compares a fresh database with the goldens,
// TestAccMigrationsUpDownUp rolls every stream back and applies it again on
// SQLite, and TestAccStreamsMigrateAlone migrates each stream up and down alone
// in an empty PostgreSQL schema. adapters/sql's
// TestAccSearchMigrationFillsStoredRecords holds 0002's backfill to the
// store's own split of a path on both engines.
package migrations
