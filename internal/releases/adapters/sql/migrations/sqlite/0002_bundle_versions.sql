-- +up
-- What release bundle v1 versions carry beyond the baseline (decision 0023):
-- the signed manifest's SHA-256 and its compact JWS, written at signing or
-- kept on receipt; who last distributed the version; the archive mark; and
-- the deprecated source_artifactory_id the creation spec may name.
ALTER TABLE release_bundles ADD COLUMN manifest_sha256 TEXT NOT NULL DEFAULT '';
ALTER TABLE release_bundles ADD COLUMN manifest_jws TEXT NOT NULL DEFAULT '';
ALTER TABLE release_bundles ADD COLUMN distributed_by TEXT NOT NULL DEFAULT '';
ALTER TABLE release_bundles ADD COLUMN archived BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE release_bundles ADD COLUMN source_artifactory_id TEXT NOT NULL DEFAULT '';
-- Distribution lists a bundle's versions and reads its LATEST newest first.
CREATE INDEX release_bundles_created ON release_bundles (name, created_at);

-- +down
DROP INDEX release_bundles_created;
ALTER TABLE release_bundles DROP COLUMN source_artifactory_id;
ALTER TABLE release_bundles DROP COLUMN archived;
ALTER TABLE release_bundles DROP COLUMN distributed_by;
ALTER TABLE release_bundles DROP COLUMN manifest_jws;
ALTER TABLE release_bundles DROP COLUMN manifest_sha256;
