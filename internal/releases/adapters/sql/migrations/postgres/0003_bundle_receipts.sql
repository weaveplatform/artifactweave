-- +up
-- What an edge receives of distribution jobs (decision 0023, "Transfer";
-- DIST-03). A job is one source's (origin's) on one stream, and stays staged
-- until its complete entry and every artifact's content have arrived; the
-- staging is then cleared and the receipt keeps the outcome, so a replayed
-- entry answers with the same status entry. Version 0003 was reserved for
-- this ticket and lands after 0005: the migrator applies every version a
-- database has not recorded, so a database at 0005 takes it on its next
-- start. Columns lists sort by are COLLATE "C", as in the baseline.
CREATE TABLE bundle_staged_manifests (
    origin                TEXT COLLATE "C" NOT NULL,
    stream                TEXT COLLATE "C" NOT NULL,
    tracker_id            BIGINT NOT NULL DEFAULT 0,
    bundle_name           TEXT NOT NULL DEFAULT '',
    bundle_version        TEXT NOT NULL DEFAULT '',
    manifest              BYTEA,
    signature             BYTEA,
    manifest_jws          TEXT NOT NULL DEFAULT '',
    description           TEXT NOT NULL DEFAULT '',
    notes                 TEXT,
    auto_create_repos     BOOLEAN NOT NULL DEFAULT FALSE,
    source_artifactory_id TEXT NOT NULL DEFAULT '',
    completed             BOOLEAN NOT NULL DEFAULT FALSE,
    artifact_count        INTEGER NOT NULL DEFAULT 0,
    manifest_sha256       TEXT NOT NULL DEFAULT '',
    updated_at            BIGINT,
    PRIMARY KEY (origin, stream)
);

-- One staged artifact entry per target path; held once its content is in
-- the blob store and referenced for the job.
CREATE TABLE bundle_staged_artifacts (
    origin       TEXT COLLATE "C" NOT NULL,
    stream       TEXT COLLATE "C" NOT NULL,
    repository   TEXT COLLATE "C" NOT NULL,
    path         TEXT COLLATE "C" NOT NULL,
    package_type TEXT NOT NULL DEFAULT '',
    props        TEXT,
    sha256       TEXT NOT NULL DEFAULT '',
    sha1         TEXT NOT NULL DEFAULT '',
    md5          TEXT NOT NULL DEFAULT '',
    size         BIGINT NOT NULL DEFAULT 0,
    held         BOOLEAN NOT NULL DEFAULT FALSE,
    PRIMARY KEY (origin, stream, repository, path),
    FOREIGN KEY (origin, stream) REFERENCES bundle_staged_manifests (origin, stream) ON DELETE CASCADE
);
-- The peer engine asks a stream which staged artifacts wait for a blob.
CREATE INDEX bundle_staged_artifacts_waiting ON bundle_staged_artifacts (stream, sha256, held);

-- A job's outcome. status is research 17's import status, which RB-07's
-- import reuses; a distribution job records FAILED or COMPLETED.
CREATE TABLE bundle_receipts (
    origin            TEXT COLLATE "C" NOT NULL,
    stream            TEXT COLLATE "C" NOT NULL,
    status            TEXT NOT NULL CHECK (status IN ('IN_PROGRESS', 'NOT_EXPORTED', 'FAILED', 'COMPLETED')),
    tracker_id        BIGINT NOT NULL DEFAULT 0,
    bundle_name       TEXT NOT NULL DEFAULT '',
    bundle_version    TEXT NOT NULL DEFAULT '',
    general_error     TEXT NOT NULL DEFAULT '',
    file_errors       TEXT,
    total_files       BIGINT NOT NULL DEFAULT 0,
    total_bytes       BIGINT NOT NULL DEFAULT 0,
    distributed_files BIGINT NOT NULL DEFAULT 0,
    distributed_bytes BIGINT NOT NULL DEFAULT 0,
    finished_at       BIGINT,
    PRIMARY KEY (origin, stream)
);

-- +down
DROP TABLE bundle_receipts;
DROP INDEX bundle_staged_artifacts_waiting;
DROP TABLE bundle_staged_artifacts;
DROP TABLE bundle_staged_manifests;
