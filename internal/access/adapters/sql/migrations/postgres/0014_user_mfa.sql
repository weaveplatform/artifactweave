-- +up
-- Each user's TOTP enrolment (docs/research/44-external-identity-sessions-mfa.md,
-- XR-19 and XR-20). secret is sealed with purpose user_mfa.secret under the
-- user name (decision 0017); confirmed is set once a valid code proved the
-- authenticator holds it; last_step is the last accepted RFC 6238 time step,
-- which a single conditional UPDATE advances so that each code is accepted
-- once. Enrolment is instance-local and never replicates (XR-24). A row goes
-- with its user.
CREATE TABLE user_mfa (
    user_name  TEXT COLLATE "C" PRIMARY KEY REFERENCES users (name) ON DELETE CASCADE,
    secret     BYTEA NOT NULL,
    confirmed  BOOLEAN NOT NULL DEFAULT FALSE,
    last_step  BIGINT NOT NULL DEFAULT 0,
    created_at BIGINT NOT NULL
);

-- +down
DROP TABLE user_mfa;
