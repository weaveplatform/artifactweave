-- +up
-- The peer each identity entity applied from another instance came from
-- (decision 0025). One table serves every federable type, so each type's own
-- table keeps its shape; the stores delete a row with its entity.
CREATE TABLE identity_origins (
    entity     TEXT COLLATE "C" NOT NULL,
    entity_key TEXT COLLATE "C" NOT NULL,
    origin     TEXT COLLATE "C" NOT NULL,
    PRIMARY KEY (entity, entity_key)
);
CREATE INDEX identity_origins_by_origin ON identity_origins (entity, origin, entity_key);

-- +down
DROP TABLE identity_origins;
