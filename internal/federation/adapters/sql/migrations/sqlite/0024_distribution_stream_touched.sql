-- #2136 takes 0024. When an edge last applied an entry of a distribution
-- stream or received content one of its staged artifacts waited for: the
-- edge fails a job whose stream stays idle past the outbox retention window
-- and then forgets it (decision 0023, "Edge cleanup as built").
-- +up
ALTER TABLE distribution_streams ADD COLUMN touched_at BIGINT;
-- +down
ALTER TABLE distribution_streams DROP COLUMN touched_at;
