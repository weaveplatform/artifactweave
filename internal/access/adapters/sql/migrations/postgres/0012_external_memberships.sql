-- +up
-- The group memberships each external identity provider's sign-ins added
-- (docs/research/44-external-identity-sessions-mfa.md, XR-06). Sign-ins only
-- add groups, but a provider whose 7.x setting replaces its groups (Crowd's
-- override_all_groups_upon_login) must remove only the memberships it gave,
-- never an administrator's. provider is the provider's kind and name joined
-- by a colon. A row goes with its membership: removing the member, or
-- deleting the group or the user, cascades to it.
CREATE TABLE external_memberships (
    provider   TEXT COLLATE "C" NOT NULL,
    group_name TEXT COLLATE "C" NOT NULL,
    user_name  TEXT COLLATE "C" NOT NULL,
    PRIMARY KEY (provider, user_name, group_name),
    FOREIGN KEY (group_name, user_name) REFERENCES group_members (group_name, user_name) ON DELETE CASCADE
);
CREATE INDEX external_memberships_by_member ON external_memberships (group_name, user_name);

-- +down
DROP TABLE external_memberships;
