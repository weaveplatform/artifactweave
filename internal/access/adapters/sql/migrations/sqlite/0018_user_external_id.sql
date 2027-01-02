-- +up
-- The identifier a provisioning client gives a user it creates through SCIM
-- (docs/research/45-scim-provisioning.md, SR-05), as user_groups.external_id
-- holds a group's. It is the client's own key: no sign-in reads it, it need
-- not be unique, and a user stored before this migration has none. It travels
-- to federated peers with the user.
ALTER TABLE users ADD COLUMN external_id TEXT NOT NULL DEFAULT '';

-- +down
ALTER TABLE users DROP COLUMN external_id;
