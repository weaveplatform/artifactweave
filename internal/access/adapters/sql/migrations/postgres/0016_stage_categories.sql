-- +up
-- An environment is also a lifecycle stage (P24 ruling R8,
-- docs/research/47-release-lifecycle.md, "Stages and lifecycle"), so the one
-- record gains what a stage has beside its name. Every environment stored
-- before this migration is a promote stage. Its times are unknown and stay 0,
-- which a read answers with the time the installation was seeded. The times
-- are milliseconds, the unit the stage operations answer in, and not the
-- microseconds of the stream's other times.
ALTER TABLE environments ADD COLUMN category TEXT NOT NULL DEFAULT 'promote';
ALTER TABLE environments ADD COLUMN created_ms BIGINT NOT NULL DEFAULT 0;
ALTER TABLE environments ADD COLUMN modified_ms BIGINT NOT NULL DEFAULT 0;

-- +down
ALTER TABLE environments DROP COLUMN modified_ms;
ALTER TABLE environments DROP COLUMN created_ms;
ALTER TABLE environments DROP COLUMN category;
