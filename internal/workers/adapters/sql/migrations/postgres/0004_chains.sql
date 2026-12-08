-- Worker Chains (#2311): a project's group of workers that share
-- properties, in clear text, and secrets, sealed as worker secrets are.
--
-- A member row's primary key is the worker, so a worker belongs to at most
-- one chain. Its reference to workers has no ON DELETE action: the service
-- refuses to delete a member (409), and the reference keeps a race from
-- leaving a member row without its worker. revision moves with every
-- update of the shared keys, so a stale update is answered 409.
--
-- Keys are COLLATE "C", so PostgreSQL orders them byte by byte, as SQLite
-- and the in-memory store do.
-- +up
CREATE TABLE worker_chains (
    key         TEXT COLLATE "C" PRIMARY KEY,
    project_key TEXT COLLATE "C" NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    revision    BIGINT NOT NULL DEFAULT 0
);
CREATE INDEX worker_chains_project ON worker_chains (project_key, key);

CREATE TABLE worker_chain_members (
    worker_key TEXT COLLATE "C" PRIMARY KEY REFERENCES workers (key),
    chain_key  TEXT COLLATE "C" NOT NULL REFERENCES worker_chains (key) ON DELETE CASCADE
);
CREATE INDEX worker_chain_members_chain ON worker_chain_members (chain_key, worker_key);

CREATE TABLE worker_chain_properties (
    chain_key TEXT COLLATE "C" NOT NULL REFERENCES worker_chains (key) ON DELETE CASCADE,
    key       TEXT COLLATE "C" NOT NULL,
    value     TEXT NOT NULL,
    PRIMARY KEY (chain_key, key)
);

CREATE TABLE worker_chain_secrets (
    chain_key TEXT COLLATE "C" NOT NULL REFERENCES worker_chains (key) ON DELETE CASCADE,
    name      TEXT COLLATE "C" NOT NULL,
    value     BYTEA,
    PRIMARY KEY (chain_key, name)
);
-- +down
DROP TABLE worker_chain_secrets;
DROP TABLE worker_chain_properties;
DROP TABLE worker_chain_members;
DROP TABLE worker_chains;
