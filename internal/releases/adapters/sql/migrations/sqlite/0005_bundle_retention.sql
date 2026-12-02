-- +up
-- Release bundle v1 retention (decision 0023, "Artifactory side"). The
-- configuration is one row, seeded off as JFrog ships its retention service:
-- disabled, nothing automatic, both rules and the deletion cap zero and no
-- cron, since JFrog documents no other default.
CREATE TABLE bundle_retention_config (
    id                               INTEGER PRIMARY KEY CHECK (id = 1),
    automatic                        BOOLEAN NOT NULL DEFAULT FALSE,
    num_of_versions_to_keep          INTEGER NOT NULL DEFAULT 0,
    max_days_to_keep                 INTEGER NOT NULL DEFAULT 0,
    cron_pattern                     TEXT NOT NULL DEFAULT '',
    max_deletions_per_background_run INTEGER NOT NULL DEFAULT 0,
    enabled                          BOOLEAN NOT NULL DEFAULT FALSE
);
INSERT INTO bundle_retention_config (id) VALUES (1);
-- The audit pages by each of the spec's order_by fields, ties broken by time
-- and insertion; bundle_name and created already have theirs.
CREATE INDEX bundle_audits_version ON bundle_audits (bundle_version, created_at, id);
CREATE INDEX bundle_audits_operation ON bundle_audits (operation, created_at, id);
CREATE INDEX bundle_audits_created_by ON bundle_audits (created_by, created_at, id);

-- +down
DROP INDEX bundle_audits_created_by;
DROP INDEX bundle_audits_operation;
DROP INDEX bundle_audits_version;
DROP TABLE bundle_retention_config;
