-- +up
CREATE INDEX archived_items_version ON archived_items(namespace, repo_key, package_type, package_name, package_version);

-- +down
DROP INDEX archived_items_version;
