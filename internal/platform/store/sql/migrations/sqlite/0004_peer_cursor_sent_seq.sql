-- TOPO-05 reserves 0004. A peer cursor's highest sequence sent, which Grid
-- monitoring reads as in progress until the peer acknowledges it.
-- +up
ALTER TABLE peer_cursors ADD COLUMN sent_seq BIGINT NOT NULL DEFAULT 0;
-- +down
ALTER TABLE peer_cursors DROP COLUMN sent_seq;
