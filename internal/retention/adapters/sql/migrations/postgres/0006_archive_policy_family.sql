-- +up
DROP INDEX archive_policies_family;
ALTER TABLE archive_policies DROP CONSTRAINT archive_policies_pkey;
ALTER TABLE archive_policies ADD PRIMARY KEY (family, key);
ALTER TABLE archive_policies ADD COLUMN extensions TEXT;
ALTER TABLE archive_policies ADD COLUMN generation TEXT NOT NULL DEFAULT '';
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
ALTER TABLE archive_policies DROP COLUMN extensions;
ALTER TABLE archive_policies DROP COLUMN generation;
ALTER TABLE archive_policies DROP CONSTRAINT archive_policies_pkey;
ALTER TABLE archive_policies ADD PRIMARY KEY (key);
CREATE INDEX archive_policies_family ON archive_policies (family, key);
