-- DIST-04 takes 0023. The distribution streams this instance exchanges, one
-- per tracker and edge (decision 0023, "Transfer"): the peer it exchanges
-- the stream with, which end it is, the job's priority and whether the
-- stream still takes entries. The engine walks these rows, not the outbox,
-- which lists every stream that ever held a sequence. Streams are listed by
-- name, so the name is COLLATE "C", ordering as SQLite does.
-- +up
CREATE TABLE distribution_streams (
    stream     TEXT COLLATE "C" PRIMARY KEY,
    peer       TEXT NOT NULL,
    role       TEXT NOT NULL CHECK (role IN ('source', 'edge')),
    priority   INTEGER NOT NULL DEFAULT 0,
    state      TEXT NOT NULL DEFAULT 'open' CHECK (state IN ('open', 'closed')),
    created_at BIGINT
);
-- +down
DROP TABLE distribution_streams;
