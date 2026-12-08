-- +up
CREATE TABLE archive_restore_failures (
    execution_id BIGINT NOT NULL REFERENCES archive_restore_jobs(execution_id) ON DELETE CASCADE,
    unit         INTEGER NOT NULL CHECK (unit >= 0),
    reason       TEXT NOT NULL CHECK (reason <> ''),
    PRIMARY KEY (execution_id, unit)
);

-- +down
DROP TABLE archive_restore_failures;
