-- A topology site is never kept as Pending Removal any more: 7.x's
-- updateGridTopology defines no force parameter, so removing a disconnected
-- site is always refused and nothing writes the mark 0021 added (#2503).
-- P19 reserves 0032 and 0033.
-- +up
ALTER TABLE topology_sites DROP COLUMN pending_removal;
-- +down
ALTER TABLE topology_sites ADD COLUMN pending_removal BOOLEAN NOT NULL DEFAULT FALSE;
