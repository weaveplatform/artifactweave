-- +up
ALTER TABLE archive_policies RENAME TO archive_policies_old;
CREATE TABLE archive_policies (
    key               TEXT NOT NULL,
    family            TEXT NOT NULL,
    description       TEXT NOT NULL DEFAULT '',
    enabled           BOOLEAN NOT NULL DEFAULT FALSE,
    cron_exp          TEXT NOT NULL DEFAULT '',
    project_key       TEXT NOT NULL DEFAULT '',
    duration_minutes  INTEGER NOT NULL DEFAULT 0,
    expiration_months INTEGER NOT NULL DEFAULT 0,
    skip_trashcan     BOOLEAN NOT NULL DEFAULT FALSE,
    created_at        BIGINT,
    updated_at        BIGINT,
    criteria          TEXT,
    extensions        TEXT,
    generation        TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (family, key)
);

INSERT INTO archive_policies (key, family, description, enabled, cron_exp, project_key, duration_minutes, expiration_months, skip_trashcan, created_at, updated_at, criteria)
SELECT key, family, description, enabled, cron_exp, project_key, duration_minutes, expiration_months, skip_trashcan, created_at, updated_at, criteria FROM archive_policies_old;
DROP TABLE archive_policies_old;
UPDATE archive_policies SET generation = 'baseline';

ALTER TABLE archive_executions ADD COLUMN policy_family TEXT NOT NULL DEFAULT '';
ALTER TABLE archive_executions ADD COLUMN project_key TEXT NOT NULL DEFAULT '';
ALTER TABLE archive_executions ADD COLUMN dry_run BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE archive_executions ADD COLUMN policy_generation TEXT NOT NULL DEFAULT '';

-- The old key was unique. Attribute surviving owners where the timestamps
-- establish that the run belongs to the surviving policy.
UPDATE archive_executions AS e
   SET policy_family = p.family, project_key = p.project_key, policy_generation = p.generation
  FROM archive_policies AS p
 WHERE e.kind = 'archive' AND e.policy_key = p.key
   AND p.family IN ('retention_v1', 'smart_v2')
   AND e.started_at >= p.created_at;

CREATE INDEX archive_executions_scope ON archive_executions (policy_family, policy_key, project_key, policy_generation, id);

-- +down
DROP INDEX archive_executions_scope;
ALTER TABLE archive_executions DROP COLUMN dry_run;
ALTER TABLE archive_executions DROP COLUMN policy_generation;
ALTER TABLE archive_executions DROP COLUMN project_key;
ALTER TABLE archive_executions DROP COLUMN policy_family;
ALTER TABLE archive_policies RENAME TO archive_policies_old;
CREATE TABLE archive_policies (
    key               TEXT PRIMARY KEY,
    family            TEXT NOT NULL,
    description       TEXT NOT NULL DEFAULT '',
    enabled           BOOLEAN NOT NULL DEFAULT FALSE,
    cron_exp          TEXT NOT NULL DEFAULT '',
    project_key       TEXT NOT NULL DEFAULT '',
    duration_minutes  INTEGER NOT NULL DEFAULT 0,
    expiration_months INTEGER NOT NULL DEFAULT 0,
    skip_trashcan     BOOLEAN NOT NULL DEFAULT FALSE,
    created_at        BIGINT,
    updated_at        BIGINT,
    criteria          TEXT
);

INSERT INTO archive_policies (key, family, description, enabled, cron_exp, project_key, duration_minutes, expiration_months, skip_trashcan, created_at, updated_at, criteria)
SELECT key, family, description, enabled, cron_exp, project_key, duration_minutes, expiration_months, skip_trashcan, created_at, updated_at, criteria FROM archive_policies_old;
DROP TABLE archive_policies_old;
CREATE INDEX archive_policies_family ON archive_policies (family, key);
