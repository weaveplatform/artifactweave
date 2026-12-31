-- +up
-- Release bundles v2 (decision 0046; FND-02). A version is addressed by its
-- storing repository, name and version, and a promotion by its version and
-- the millisecond it was created at, as the Lifecycle API addresses it:
-- that is why every time here is Unix milliseconds, in a column whose name
-- ends _ms, and 0 for a time not set. Lists (messages, repositories,
-- properties, source ids) are JSON text, NULL when empty. current_stage,
-- current_promotion_ms and release_status are written with the version's
-- promotions by the lifecycle service; nothing derives them here. A deleted
-- version keeps the version and its files in one snapshot and has no
-- foreign key, because the version's row is gone. No column is sealed and
-- no table references a v1 table.
CREATE TABLE release_bundle_v2_versions (
    repository           TEXT COLLATE "C" NOT NULL,
    name                 TEXT COLLATE "C" NOT NULL,
    version              TEXT COLLATE "C" NOT NULL,
    project_key          TEXT NOT NULL DEFAULT '',
    origin               TEXT NOT NULL,
    status               TEXT NOT NULL,
    messages             TEXT,
    tag                  TEXT NOT NULL DEFAULT '',
    key_name             TEXT NOT NULL DEFAULT '',
    manifest_sha256      TEXT NOT NULL DEFAULT '',
    service_id           TEXT NOT NULL DEFAULT '',
    created_by           TEXT COLLATE "C" NOT NULL DEFAULT '',
    created_ms           BIGINT NOT NULL,
    updated_ms           BIGINT NOT NULL,
    artifact_count       BIGINT NOT NULL DEFAULT 0,
    current_stage        TEXT NOT NULL DEFAULT '',
    current_promotion_ms BIGINT NOT NULL DEFAULT 0,
    release_status       TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (repository, name, version)
);
CREATE INDEX release_bundle_v2_versions_created ON release_bundle_v2_versions (repository, created_ms);
CREATE INDEX release_bundle_v2_versions_stage ON release_bundle_v2_versions (repository, current_stage);

CREATE TABLE release_bundle_v2_files (
    repository        TEXT COLLATE "C" NOT NULL,
    name              TEXT COLLATE "C" NOT NULL,
    version           TEXT COLLATE "C" NOT NULL,
    package_type      TEXT COLLATE "C" NOT NULL,
    path              TEXT COLLATE "C" NOT NULL,
    source_repository TEXT NOT NULL DEFAULT '',
    sha256            TEXT NOT NULL DEFAULT '',
    size              BIGINT NOT NULL DEFAULT 0,
    package_name      TEXT NOT NULL DEFAULT '',
    package_version   TEXT NOT NULL DEFAULT '',
    role              TEXT NOT NULL DEFAULT '',
    source_ids        TEXT,
    properties        TEXT,
    position          BIGINT NOT NULL DEFAULT 0,
    PRIMARY KEY (repository, name, version, package_type, path),
    FOREIGN KEY (repository, name, version)
        REFERENCES release_bundle_v2_versions (repository, name, version) ON DELETE CASCADE
);
CREATE INDEX release_bundle_v2_files_position ON release_bundle_v2_files (repository, name, version, position);
CREATE INDEX release_bundle_v2_files_sha256 ON release_bundle_v2_files (sha256);
CREATE INDEX release_bundle_v2_files_source ON release_bundle_v2_files (source_repository, path);

CREATE TABLE release_bundle_v2_promotions (
    repository            TEXT COLLATE "C" NOT NULL,
    name                  TEXT COLLATE "C" NOT NULL,
    version               TEXT COLLATE "C" NOT NULL,
    created_ms            BIGINT NOT NULL,
    stage                 TEXT COLLATE "C" NOT NULL,
    source_stage          TEXT NOT NULL DEFAULT '',
    status                TEXT NOT NULL,
    messages              TEXT,
    operation             TEXT NOT NULL DEFAULT '',
    included_repositories TEXT,
    excluded_repositories TEXT,
    properties            TEXT,
    key_name              TEXT NOT NULL DEFAULT '',
    service_id            TEXT NOT NULL DEFAULT '',
    created_by            TEXT COLLATE "C" NOT NULL DEFAULT '',
    PRIMARY KEY (repository, name, version, created_ms),
    FOREIGN KEY (repository, name, version)
        REFERENCES release_bundle_v2_versions (repository, name, version) ON DELETE CASCADE
);
CREATE INDEX release_bundle_v2_promotions_stage ON release_bundle_v2_promotions (repository, stage, created_ms);

CREATE TABLE release_bundle_v2_promoted_files (
    repository        TEXT COLLATE "C" NOT NULL,
    name              TEXT COLLATE "C" NOT NULL,
    version           TEXT COLLATE "C" NOT NULL,
    created_ms        BIGINT NOT NULL,
    target_repository TEXT COLLATE "C" NOT NULL,
    target_path       TEXT COLLATE "C" NOT NULL,
    sha256            TEXT NOT NULL DEFAULT '',
    package_type      TEXT NOT NULL DEFAULT '',
    placed            BOOLEAN NOT NULL DEFAULT FALSE,
    PRIMARY KEY (repository, name, version, created_ms, target_repository, target_path),
    FOREIGN KEY (repository, name, version, created_ms)
        REFERENCES release_bundle_v2_promotions (repository, name, version, created_ms) ON DELETE CASCADE
);
CREATE INDEX release_bundle_v2_promoted_files_target ON release_bundle_v2_promoted_files (target_repository, target_path);

CREATE TABLE release_bundle_v2_deleted (
    repository TEXT COLLATE "C" NOT NULL,
    name       TEXT COLLATE "C" NOT NULL,
    version    TEXT COLLATE "C" NOT NULL,
    deleted_by TEXT NOT NULL DEFAULT '',
    deleted_ms BIGINT NOT NULL,
    snapshot   TEXT NOT NULL,
    PRIMARY KEY (repository, name, version)
);

-- +down
DROP TABLE release_bundle_v2_deleted;
DROP TABLE release_bundle_v2_promoted_files;
DROP TABLE release_bundle_v2_promotions;
DROP TABLE release_bundle_v2_files;
DROP TABLE release_bundle_v2_versions;
