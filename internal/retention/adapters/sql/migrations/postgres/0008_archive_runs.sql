-- +up
CREATE TABLE archive_schedule_owners (
    family     TEXT NOT NULL,
    policy_key TEXT NOT NULL,
    owner      TEXT NOT NULL,
    PRIMARY KEY (family, policy_key),
    FOREIGN KEY (family, policy_key) REFERENCES archive_policies(family, key) ON DELETE CASCADE
);

CREATE TABLE archive_run_state (
    run_id      BIGINT PRIMARY KEY REFERENCES archive_executions(id) ON DELETE CASCADE,
    occurrence TEXT UNIQUE,
    snapshot    TEXT NOT NULL,
    selected    BOOLEAN NOT NULL,
    next_unit   BIGINT NOT NULL,
    unit_count  BIGINT NOT NULL,
    stop        BOOLEAN NOT NULL,
    reason      TEXT NOT NULL,
    CHECK (next_unit > 0)
);

CREATE TABLE archive_run_units (
    run_id    BIGINT NOT NULL REFERENCES archive_run_state(run_id) ON DELETE CASCADE,
    ordinal   BIGINT NOT NULL,
    candidate TEXT NOT NULL,
    state     TEXT NOT NULL,
    reason    TEXT NOT NULL,
    PRIMARY KEY (run_id, ordinal),
    CHECK (ordinal > 0)
);

-- +down
DROP TABLE archive_schedule_owners;
DROP TABLE archive_run_units;
DROP TABLE archive_run_state;
