-- AFED-03 reserves 0019. A target's force_override and its pause and last
-- full broadcast; a target's record of each source's broadcast selection;
-- and the identity changes a target holds, pending or in conflict. Held
-- changes are listed by key, so the keys are COLLATE "C", ordering as SQLite
-- does.
-- +up
ALTER TABLE access_federation_targets ADD COLUMN force_override BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE access_federation_targets ADD COLUMN paused_at BIGINT;
ALTER TABLE access_federation_targets ADD COLUMN broadcast_at BIGINT;
CREATE TABLE access_federation_sources (
    origin             TEXT COLLATE "C" PRIMARY KEY,
    entities           TEXT,
    permission_filters TEXT,
    group_filters      TEXT,
    force_override     BOOLEAN NOT NULL DEFAULT FALSE,
    broadcast_at       BIGINT
);
CREATE TABLE access_federation_held (
    origin     TEXT COLLATE "C" NOT NULL,
    entity     TEXT COLLATE "C" NOT NULL,
    entity_key TEXT COLLATE "C" NOT NULL,
    reason     TEXT NOT NULL CHECK (reason IN ('pending', 'conflict')),
    override   BOOLEAN NOT NULL DEFAULT FALSE,
    change     TEXT NOT NULL,
    message    TEXT NOT NULL DEFAULT '',
    held_at    BIGINT,
    PRIMARY KEY (origin, entity, entity_key)
);
-- +down
DROP TABLE access_federation_held;
DROP TABLE access_federation_sources;
ALTER TABLE access_federation_targets DROP COLUMN broadcast_at;
ALTER TABLE access_federation_targets DROP COLUMN paused_at;
ALTER TABLE access_federation_targets DROP COLUMN force_override;
