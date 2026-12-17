-- CLONE-01 (#2395): `artifactweave instance clone` records the identity a
-- restored copy was prepared from and when, so a re-run after a crash is
-- recognised and the token service still accepts the previous issuer's
-- subjects in its owner checks.
-- +up
ALTER TABLE instance ADD COLUMN cloned_from TEXT NOT NULL DEFAULT '';
ALTER TABLE instance ADD COLUMN cloned_at BIGINT;
-- +down
ALTER TABLE instance DROP COLUMN cloned_at;
ALTER TABLE instance DROP COLUMN cloned_from;
