-- Worker definitions as the Workers API saves them (#2249): the creating
-- principal, the v2 version, and the properties, in clear text. The
-- schedule and the artifact filter stay in filter_doc, as sent.
--
-- The property key is COLLATE "C", so PostgreSQL orders it byte by byte,
-- as SQLite and the in-memory store do.
-- +up
ALTER TABLE workers ADD COLUMN created_by TEXT NOT NULL DEFAULT '';
ALTER TABLE workers ADD COLUMN version_number TEXT NOT NULL DEFAULT '';
ALTER TABLE workers ADD COLUMN version_commit_sha TEXT NOT NULL DEFAULT '';
ALTER TABLE workers ADD COLUMN version_description TEXT NOT NULL DEFAULT '';

CREATE TABLE worker_properties (
    worker_key TEXT COLLATE "C" NOT NULL REFERENCES workers (key) ON DELETE CASCADE,
    key        TEXT COLLATE "C" NOT NULL,
    value      TEXT NOT NULL,
    PRIMARY KEY (worker_key, key)
);
-- +down
DROP TABLE worker_properties;
ALTER TABLE workers DROP COLUMN version_description;
ALTER TABLE workers DROP COLUMN version_commit_sha;
ALTER TABLE workers DROP COLUMN version_number;
ALTER TABLE workers DROP COLUMN created_by;
