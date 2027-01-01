-- +up
-- When a version's file was created at its path in the repository it was
-- taken from, in Unix milliseconds, 0 for a file taken from another release
-- bundle, which has no such time (RB-05, #2843). A draft update compares it
-- with a new file's to choose between two files of one package type and
-- path with the same content, as a create chooses among its own sources.
ALTER TABLE release_bundle_v2_files ADD COLUMN source_created_ms INTEGER NOT NULL DEFAULT 0;

-- +down
ALTER TABLE release_bundle_v2_files DROP COLUMN source_created_ms;
