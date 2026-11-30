-- A Grid topology keeps a site an update removed while it was not reachable
-- until a later update completes the removal (#2010, decision 0025: the
-- site reads Pending Removal meanwhile). AFED-03 reserves 0019 and TOPO-02
-- 0020.
-- +up
ALTER TABLE topology_sites ADD COLUMN pending_removal BOOLEAN NOT NULL DEFAULT FALSE;
-- +down
ALTER TABLE topology_sites DROP COLUMN pending_removal;
