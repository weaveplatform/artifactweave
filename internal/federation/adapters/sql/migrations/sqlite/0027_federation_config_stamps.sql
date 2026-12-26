-- The order of a federated repository's configurations (decision 0022,
-- "Configuration order", #2711): how many changes the stored configuration
-- has been through and the instance that made the last one. A repository
-- with no row has counter 0, a configuration nothing stamped. The table is
-- the federation module's and not two columns of the artifacts module's
-- repositories row, so the comparison stays with the module that makes it,
-- and the row outlives the repository: a repository deleted and created
-- again here continues from the counter it had, or the members that still
-- hold the old one would refuse the new one as older.
-- +up
CREATE TABLE federation_config_stamps (
    repo_key TEXT NOT NULL PRIMARY KEY,
    counter  BIGINT NOT NULL DEFAULT 0,
    origin   TEXT NOT NULL DEFAULT ''
);
-- +down
DROP TABLE federation_config_stamps;
