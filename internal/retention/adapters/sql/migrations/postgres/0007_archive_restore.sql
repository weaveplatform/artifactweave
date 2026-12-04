-- +up
CREATE TABLE archive_restore_jobs (
    execution_id BIGINT PRIMARY KEY REFERENCES archive_executions(id) ON DELETE CASCADE,
    plan         TEXT NOT NULL
);
CREATE TABLE archive_restore_progress (
    execution_id BIGINT PRIMARY KEY REFERENCES archive_restore_jobs(execution_id) ON DELETE CASCADE,
    next_unit    INTEGER NOT NULL DEFAULT 0 CHECK (next_unit >= 0),
    unit_count   INTEGER NOT NULL CHECK (unit_count > 0 AND next_unit <= unit_count)
);

-- +down
DROP TABLE archive_restore_progress;
DROP TABLE archive_restore_jobs;
