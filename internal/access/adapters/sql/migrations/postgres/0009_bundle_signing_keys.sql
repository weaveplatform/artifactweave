-- +up
-- Release bundle signing keys (decision 0023), apart from the access token
-- keys in signing_keys: a default flag shared across one table would let a
-- bundle key made default unseat the token key. private_key and passphrase
-- are sealed under the alias (decision 0017). The partial index keeps at
-- most one default.
CREATE TABLE bundle_signing_keys (
    alias       TEXT COLLATE "C" PRIMARY KEY,
    public_key  TEXT NOT NULL,
    fingerprint TEXT NOT NULL,
    private_key BYTEA,
    passphrase  BYTEA,
    is_default  BOOLEAN NOT NULL DEFAULT FALSE,
    created_at  BIGINT
);
CREATE UNIQUE INDEX bundle_signing_keys_default ON bundle_signing_keys (is_default) WHERE is_default;

-- No token key ever used the flag and no bundle key was ever written to
-- signing_keys, so it goes without a data copy.
ALTER TABLE signing_keys DROP COLUMN is_default;

-- +down
ALTER TABLE signing_keys ADD COLUMN is_default BOOLEAN NOT NULL DEFAULT FALSE;
DROP TABLE bundle_signing_keys;
