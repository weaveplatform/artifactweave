-- +up
ALTER TABLE archived_items ADD COLUMN archive_project_key TEXT;
ALTER TABLE archived_items ADD COLUMN archive_project_incarnation TEXT CHECK (
    (archive_project_key IS NULL AND archive_project_incarnation IS NULL)
    OR (archive_project_key IS NOT NULL AND archive_project_incarnation IS NOT NULL
        AND (archive_project_key = '') = (archive_project_incarnation = ''))
);
CREATE INDEX archived_items_project ON archived_items(archive_project_key, archive_project_incarnation, id);

-- +down
DROP INDEX archived_items_project;
ALTER TABLE archived_items DROP COLUMN archive_project_incarnation;
ALTER TABLE archived_items DROP COLUMN archive_project_key;
