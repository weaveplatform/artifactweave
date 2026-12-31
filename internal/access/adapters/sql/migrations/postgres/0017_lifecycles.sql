-- +up
-- A project's lifecycle, and with project_key '' the installation's: the
-- promote stages in order (docs/research/47-release-lifecycle.md, "Stages and
-- lifecycle"). The release stage is always PROD and is not stored. A row in
-- lifecycles tells a lifecycle set to no stages from one never set, which
-- reads as the default DEV.
CREATE TABLE lifecycles (
    project_key TEXT COLLATE "C" PRIMARY KEY
);
CREATE TABLE lifecycle_stages (
    project_key TEXT COLLATE "C" NOT NULL,
    position    INTEGER NOT NULL,
    stage       TEXT COLLATE "C" NOT NULL,
    PRIMARY KEY (project_key, position)
);
CREATE UNIQUE INDEX lifecycle_stages_once ON lifecycle_stages (project_key, stage);
CREATE INDEX lifecycle_stages_stage ON lifecycle_stages (stage);

-- +down
DROP TABLE lifecycle_stages;
DROP TABLE lifecycles;
