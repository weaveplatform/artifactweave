-- +up
-- What a promotion keeps for the work that places its files, and the marks
-- on a promoted file that another promotion has since taken (PRO-01, #2845).
-- overwrite_strategy, included_paths and excluded_paths are the request's:
-- each batch plans the files again from them. finalized_draft says the
-- request made a draft final, so the work copies the version's files first.
ALTER TABLE release_bundle_v2_promotions ADD COLUMN overwrite_strategy TEXT NOT NULL DEFAULT '';
ALTER TABLE release_bundle_v2_promotions ADD COLUMN included_paths TEXT;
ALTER TABLE release_bundle_v2_promotions ADD COLUMN excluded_paths TEXT;
ALTER TABLE release_bundle_v2_promotions ADD COLUMN finalized_draft BOOLEAN NOT NULL DEFAULT FALSE;
-- moved_by_ms is the creation time, in Unix milliseconds, of the promotion
-- whose move took the file, NULL when none did. overwritten says a later
-- promotion replaced the content at the path. A file with either mark stays
-- recorded and is no longer protected for its promotion.
ALTER TABLE release_bundle_v2_promoted_files ADD COLUMN moved_by_ms INTEGER;
ALTER TABLE release_bundle_v2_promoted_files ADD COLUMN overwritten BOOLEAN NOT NULL DEFAULT FALSE;

-- +down
ALTER TABLE release_bundle_v2_promoted_files DROP COLUMN overwritten;
ALTER TABLE release_bundle_v2_promoted_files DROP COLUMN moved_by_ms;
ALTER TABLE release_bundle_v2_promotions DROP COLUMN finalized_draft;
ALTER TABLE release_bundle_v2_promotions DROP COLUMN excluded_paths;
ALTER TABLE release_bundle_v2_promotions DROP COLUMN included_paths;
ALTER TABLE release_bundle_v2_promotions DROP COLUMN overwrite_strategy;
