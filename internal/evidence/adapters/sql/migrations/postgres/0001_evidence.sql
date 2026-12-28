-- Evidence (P23, #2762): signed documents about a subject, with the
-- server's decision about each signature.
--
-- The subject's scope has its own columns, because the read operations
-- filter by it and the subject's permissions decide who may read a record.
-- A verdict is a row of its own, written once with the record: nothing that
-- updates a record, such as a revocation, can touch the verdict (P23
-- ruling 64). No reference leaves the stream (decision 0044): the subject's
-- repository is a name, and a record outlives the repository it names.
--
-- created_at is NOT NULL, so the list's order, newest first and then by
-- id, never meets a NULL, which the two engines would sort differently.
--
-- Keys are COLLATE "C", so PostgreSQL orders them byte by byte, as SQLite
-- and the in-memory store do.
-- +up
CREATE TABLE evidence_records (
    id                  TEXT COLLATE "C" PRIMARY KEY,
    subject_type        TEXT NOT NULL,
    subject_repo        TEXT COLLATE "C" NOT NULL DEFAULT '',
    subject_path        TEXT COLLATE "C" NOT NULL DEFAULT '',
    subject_sha256      TEXT NOT NULL DEFAULT '',
    subject_name        TEXT NOT NULL DEFAULT '',
    subject_version     TEXT NOT NULL DEFAULT '',
    entity_type         TEXT NOT NULL DEFAULT '',
    entity_id           TEXT NOT NULL DEFAULT '',
    subject_project     TEXT NOT NULL DEFAULT '',
    subject_application TEXT NOT NULL DEFAULT '',
    name                TEXT NOT NULL DEFAULT '',
    path                TEXT NOT NULL DEFAULT '',
    sha256              TEXT NOT NULL DEFAULT '',
    size                BIGINT NOT NULL DEFAULT 0,
    predicate_type      TEXT NOT NULL DEFAULT '',
    predicate_slug      TEXT NOT NULL DEFAULT '',
    predicate_category  TEXT NOT NULL DEFAULT '',
    provider_id         TEXT NOT NULL DEFAULT '',
    stage               TEXT NOT NULL DEFAULT '',
    created_at          BIGINT NOT NULL,
    created_by          TEXT NOT NULL DEFAULT '',
    revoked_at          BIGINT,
    revoked_by          TEXT NOT NULL DEFAULT ''
);
CREATE INDEX evidence_records_subject ON evidence_records (subject_repo, subject_path, subject_sha256);
CREATE INDEX evidence_records_created ON evidence_records (created_at, id);

CREATE TABLE evidence_verdicts (
    evidence_id         TEXT COLLATE "C" PRIMARY KEY REFERENCES evidence_records (id) ON DELETE CASCADE,
    signature           TEXT NOT NULL DEFAULT '',
    key_alias           TEXT NOT NULL DEFAULT '',
    key_fingerprint     TEXT NOT NULL DEFAULT '',
    signer_rule         TEXT NOT NULL DEFAULT '',
    certificate_issuer  TEXT NOT NULL DEFAULT '',
    certificate_subject TEXT NOT NULL DEFAULT '',
    trust_root_digest   TEXT NOT NULL DEFAULT '',
    reason              TEXT NOT NULL DEFAULT '',
    decided_at          BIGINT
);

CREATE TABLE evidence_attachments (
    evidence_id TEXT COLLATE "C" NOT NULL REFERENCES evidence_records (id) ON DELETE CASCADE,
    ordinal     INTEGER NOT NULL,
    name        TEXT NOT NULL DEFAULT '',
    sha256      TEXT NOT NULL DEFAULT '',
    kind        TEXT NOT NULL DEFAULT '',
    path        TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (evidence_id, ordinal)
);
-- +down
DROP TABLE evidence_attachments;
DROP TABLE evidence_verdicts;
DROP TABLE evidence_records;
