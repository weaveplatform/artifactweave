-- +up
-- Remote delete (decision 0023, "Distribution"; DIST-06). A delete tracker
-- keeps the request's on_success, keep or delete, which decides whether the
-- source's version goes once every edge removed it; a distribute tracker
-- keeps it empty. An edge stages a remote delete job as it stages a
-- distribution, marked removal, with the version its delete entry names.
-- An edge keeps the files another received version also lists, which it
-- finds by target path. Version 0006 is reserved for RB-07.
ALTER TABLE distribution_trackers ADD COLUMN on_success TEXT NOT NULL DEFAULT '';
ALTER TABLE bundle_staged_manifests ADD COLUMN removal BOOLEAN NOT NULL DEFAULT FALSE;
CREATE INDEX bundle_artifacts_target ON bundle_artifacts (target_path);

-- +down
DROP INDEX bundle_artifacts_target;
ALTER TABLE bundle_staged_manifests DROP COLUMN removal;
ALTER TABLE distribution_trackers DROP COLUMN on_success;
