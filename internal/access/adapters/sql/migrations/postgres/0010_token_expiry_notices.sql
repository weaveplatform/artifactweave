-- +up
-- When the expiry sweep announced the token's coming expiry to the
-- BEFORE_TOKEN_EXPIRY workers (HOOK-08), in Unix microseconds; NULL until
-- then. The sweep marks a token in the transaction that queues the runs, so
-- each token is announced once across sweeps and instances.
ALTER TABLE tokens ADD COLUMN expiry_notified_at BIGINT;

-- +down
ALTER TABLE tokens DROP COLUMN expiry_notified_at;
