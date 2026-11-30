-- TOPO-02 takes 0020; AFED-03 reserves 0019. The id pfed gives a follower
-- JPD it adds: unique among the peers that have one, since pfed's paths and
-- federations' connection groups name the follower by it.
-- +up
ALTER TABLE peers ADD COLUMN follower_id TEXT NOT NULL DEFAULT '';
CREATE UNIQUE INDEX peers_follower_id ON peers (follower_id) WHERE follower_id <> '';
-- +down
DROP INDEX peers_follower_id;
ALTER TABLE peers DROP COLUMN follower_id;
