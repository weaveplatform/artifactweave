-- The execution record and the back-off of the engine (#2253): the history
-- fields research 17 confirms, the error code, and each worker's failure
-- window and back-off level. Rows written before it keep the defaults; no
-- backfill (pre-release rule 15).
--
-- The trace id is unique only once set, so rows that predate it, all '',
-- never collide. It is COLLATE "C" like the execution id.
-- +up
ALTER TABLE worker_executions ADD COLUMN trace_id TEXT COLLATE "C" NOT NULL DEFAULT '';
ALTER TABLE worker_executions ADD COLUMN triggered_by TEXT NOT NULL DEFAULT '';
ALTER TABLE worker_executions ADD COLUMN test_run BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE worker_executions ADD COLUMN executed_version TEXT NOT NULL DEFAULT '';
ALTER TABLE worker_executions ADD COLUMN project_key TEXT NOT NULL DEFAULT '';
ALTER TABLE worker_executions ADD COLUMN ended_at BIGINT;
ALTER TABLE worker_executions ADD COLUMN error_code TEXT NOT NULL DEFAULT '';
ALTER TABLE worker_executions ADD COLUMN truncated BOOLEAN NOT NULL DEFAULT FALSE;
CREATE UNIQUE INDEX worker_executions_trace ON worker_executions (trace_id) WHERE trace_id <> '';
CREATE INDEX worker_executions_filter ON worker_executions (worker_key, test_run, started_at, id);

ALTER TABLE workers ADD COLUMN failure_window_start BIGINT;
ALTER TABLE workers ADD COLUMN backoff_level INTEGER NOT NULL DEFAULT 0;
ALTER TABLE workers ADD COLUMN backoff_reset_at BIGINT;
-- +down
ALTER TABLE workers DROP COLUMN backoff_reset_at;
ALTER TABLE workers DROP COLUMN backoff_level;
ALTER TABLE workers DROP COLUMN failure_window_start;

DROP INDEX worker_executions_filter;
DROP INDEX worker_executions_trace;
ALTER TABLE worker_executions DROP COLUMN truncated;
ALTER TABLE worker_executions DROP COLUMN error_code;
ALTER TABLE worker_executions DROP COLUMN ended_at;
ALTER TABLE worker_executions DROP COLUMN project_key;
ALTER TABLE worker_executions DROP COLUMN executed_version;
ALTER TABLE worker_executions DROP COLUMN test_run;
ALTER TABLE worker_executions DROP COLUMN triggered_by;
ALTER TABLE worker_executions DROP COLUMN trace_id;
