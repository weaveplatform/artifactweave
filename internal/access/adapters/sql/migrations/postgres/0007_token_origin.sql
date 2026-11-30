-- +up
-- The instance a token record came from; '' for a token issued here. Only a
-- record from a peer lets that peer's imported token keys verify its JWT.
ALTER TABLE tokens ADD COLUMN origin TEXT NOT NULL DEFAULT '';

-- +down
ALTER TABLE tokens DROP COLUMN origin;
