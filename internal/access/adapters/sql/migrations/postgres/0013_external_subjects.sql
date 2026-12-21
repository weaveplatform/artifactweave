-- +up
-- Each external identity provider's stable subject for the stored users its
-- sign-ins created or linked (docs/research/44-external-identity-sessions-mfa.md,
-- XR-03): an IdP may let a person rename themselves, so a later sign-in under
-- the same username with another subject is refused rather than taken for
-- that user. provider is the provider's kind and name joined by a colon. A
-- row goes with its user.
CREATE TABLE external_subjects (
    provider  TEXT COLLATE "C" NOT NULL,
    user_name TEXT COLLATE "C" NOT NULL REFERENCES users (name) ON DELETE CASCADE,
    subject   TEXT COLLATE "C" NOT NULL,
    PRIMARY KEY (provider, user_name)
);
CREATE INDEX external_subjects_by_user ON external_subjects (user_name);

-- +down
DROP TABLE external_subjects;
