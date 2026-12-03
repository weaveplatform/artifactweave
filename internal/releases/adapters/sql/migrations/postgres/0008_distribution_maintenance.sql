-- +up
-- Distribution maintenance (decision 0023, "Distribution"; DIST-07). A
-- maintenance token is kept by its SHA-256 alone, with the one action it
-- runs and its expiry; redeeming it deletes the row, so it runs once.
-- Stuck distributions and STOP_ALL read the trackers not yet finished, which
-- the partial index keeps cheap however long the finished history grows.
-- Version 0006 stays unused: it was reserved for RB-07, which needed none.
CREATE TABLE distribution_maintenance_tokens (
    token_hash TEXT COLLATE "C" PRIMARY KEY,
    action     TEXT NOT NULL CHECK (action IN ('UNLOCK_STUCK', 'STOP_ALL')),
    expires_at BIGINT NOT NULL
);
CREATE INDEX distribution_trackers_unfinished ON distribution_trackers (created_at, id) WHERE finished_at IS NULL;

-- +down
DROP INDEX distribution_trackers_unfinished;
DROP TABLE distribution_maintenance_tokens;
