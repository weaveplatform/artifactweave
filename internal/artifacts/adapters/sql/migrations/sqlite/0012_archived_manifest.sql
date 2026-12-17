-- +up
-- One row of each archived package version carries the Smart Archiving
-- manifest name; the rest stay NULL, which a unique index leaves distinct.
ALTER TABLE archived_items ADD COLUMN manifest_name TEXT;
CREATE UNIQUE INDEX archived_items_manifest ON archived_items(namespace, manifest_name);

-- +down
DROP INDEX archived_items_manifest;
ALTER TABLE archived_items DROP COLUMN manifest_name;
