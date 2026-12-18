-- +up
-- The repository-wide sharing mode a share was made with (READ_WRITE,
-- READ_ONLY, READ_ONLY_PROXIED or READ_WRITE_PROXIED, Artifactory 7.174.0's
-- mode query parameter), '' while the repository is shared with no one. The
-- proxied modes grant no direct permission, so the mode cannot be derived
-- from shared_read_only. shared_with_all_at and shared_at are when the
-- all-project share and each target share were made, in Unix microseconds,
-- kept across later saves: projectScopedConsumers reports them as created.
ALTER TABLE project_repositories ADD COLUMN share_mode TEXT NOT NULL DEFAULT '';
ALTER TABLE project_repositories ADD COLUMN shared_with_all_at BIGINT;
ALTER TABLE project_repository_shares ADD COLUMN shared_at BIGINT;

-- +down
ALTER TABLE project_repository_shares DROP COLUMN shared_at;
ALTER TABLE project_repositories DROP COLUMN shared_with_all_at;
ALTER TABLE project_repositories DROP COLUMN share_mode;
