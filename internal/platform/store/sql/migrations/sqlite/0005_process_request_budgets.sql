-- SQLite counts request budgets in the memory of the one process that opens
-- it (issue 2045): a charge per request took the one writer and starved it
-- under load. The tables are unused there. PostgreSQL, which replicas share,
-- keeps them, so this version has no PostgreSQL file.
-- +up
DROP TABLE request_budgets;
DROP TABLE request_budget_guard;
-- +down
CREATE TABLE request_budget_guard (
    id BIGINT PRIMARY KEY CHECK (id = 1)
);
INSERT INTO request_budget_guard (id) VALUES (1);

CREATE TABLE request_budgets (
    key_hash  TEXT PRIMARY KEY,
    used      BIGINT NOT NULL CHECK (used >= 0),
    resets_at BIGINT NOT NULL
);
CREATE INDEX request_budgets_expiry ON request_budgets (resets_at, key_hash);
