-- +up
-- Marks a user that SCIM created and that has never signed in (P22 owner
-- decision 47, docs/research/45-scim-provisioning.md, SR-31). While it is
-- set, only the provider scim.sign_in_provider names may sign the user in,
-- and that first sign-in clears it; nothing sets it again, and no user write
-- changes it. Every user stored before this migration has signed in or was
-- created by an administrator, so each starts cleared. The mark travels to
-- federated peers with the user (owner decision 55).
ALTER TABLE users ADD COLUMN sign_in_pending BOOLEAN NOT NULL DEFAULT FALSE;

-- +down
ALTER TABLE users DROP COLUMN sign_in_pending;
