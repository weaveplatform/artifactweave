-- A request budget charge is one statement, request_budget_take (issue
-- 2060). It used to lock request_budget_guard and then run its queries and
-- commit from the client, so every charge of every replica held that one row
-- across seven round trips and a WAL flush, and on a loaded host the queue
-- outgrew the 500 ms budget deadline. The function locks only the counters it
-- charges, in key order so two charges cannot deadlock, and its implicit
-- transaction commits on the server without waiting for the flush.
-- request_budget_capacity replaces the guard: it counts the rows of
-- request_budgets, so the MaxKeys check reads one row instead of counting the
-- table, and only a charge that creates or prunes counters locks it, last.
-- Version 0005 is SQLite's only.
-- +up
DROP TABLE request_budget_guard;
CREATE TABLE request_budget_capacity (
    id       BIGINT PRIMARY KEY CHECK (id = 1),
    counters BIGINT NOT NULL CHECK (counters >= 0)
);
INSERT INTO request_budget_capacity (id, counters) SELECT 1, COUNT(*) FROM request_budgets;

-- request_budget_take charges one request against the counters p_keys
-- names: all or none, as apilimit.RequestBudgetStore describes. It returns a
-- row per key, in p_keys order: the outcome ('allowed', 'refused' or
-- 'full', the same on every row), the requests the window had used before
-- this charge and the window's end, both in UnixMicro.
CREATE FUNCTION request_budget_take(
    p_keys     TEXT[],
    p_limits   BIGINT[],
    p_resets   BIGINT[],
    p_now      BIGINT,
    p_max_keys BIGINT
) RETURNS TABLE (outcome TEXT, used_before BIGINT, window_end BIGINT)
LANGUAGE plpgsql AS $$
DECLARE
    v_used    BIGINT[] := array_fill(0::BIGINT, ARRAY[cardinality(p_keys)]);
    v_reset   BIGINT[] := p_resets;
    v_created TEXT[] := '{}';
    v_allowed BOOLEAN := TRUE;
    v_full    BOOLEAN := FALSE;
    v_pruned  BIGINT;
    v_delta   BIGINT;
    v_i       INT;
    v_u       BIGINT;
    v_r       BIGINT;
BEGIN
    -- A crash can lose the last few charges, which undercounts a window and
    -- never refuses a request; waiting for the flush would hold the hot
    -- counters' locks for it.
    PERFORM set_config('synchronous_commit', 'off', true);
    FOR v_i IN
        SELECT k.o::INT FROM unnest(p_keys) WITH ORDINALITY AS k (key_hash, o)
        ORDER BY k.key_hash COLLATE "C"
    LOOP
        LOOP
            SELECT b.used, b.resets_at INTO v_u, v_r
            FROM request_budgets b WHERE b.key_hash = p_keys[v_i] FOR UPDATE;
            EXIT WHEN FOUND;
            -- A concurrent charge creating the same counter makes this wait
            -- for its end; the row it committed is then locked above.
            INSERT INTO request_budgets (key_hash, used, resets_at)
            VALUES (p_keys[v_i], 0, p_resets[v_i])
            ON CONFLICT (key_hash) DO NOTHING;
            IF FOUND THEN
                v_created := v_created || p_keys[v_i];
                v_u := 0;
                v_r := p_resets[v_i];
                EXIT;
            END IF;
        END LOOP;
        -- A window that has not ended is kept even when this request's clock
        -- computes an earlier reset, so a late request never shortens it.
        IF v_r > p_now THEN
            v_used[v_i] := v_u;
            v_reset[v_i] := v_r;
        END IF;
        v_allowed := v_allowed AND v_used[v_i] < p_limits[v_i];
    END LOOP;
    IF NOT v_allowed AND cardinality(v_created) > 0 THEN
        DELETE FROM request_budgets WHERE key_hash = ANY (v_created);
        v_created := '{}';
    END IF;
    -- SKIP LOCKED: pruning never waits, so it adds no lock order. The
    -- charged keys are excluded because this transaction holds them.
    WITH gone AS (
        DELETE FROM request_budgets WHERE key_hash IN (
            SELECT e.key_hash FROM request_budgets e
            WHERE e.resets_at <= p_now AND NOT e.key_hash = ANY (p_keys)
            ORDER BY e.resets_at, e.key_hash
            LIMIT 128
            FOR UPDATE SKIP LOCKED
        )
        RETURNING 1
    )
    SELECT COUNT(*) INTO v_pruned FROM gone;
    -- The capacity row is always the last lock a charge takes, so its holder
    -- waits for nothing else.
    v_delta := cardinality(v_created) - v_pruned;
    IF cardinality(v_created) > 0 THEN
        UPDATE request_budget_capacity SET counters = counters + v_delta
        WHERE id = 1 AND counters + v_delta <= p_max_keys;
        IF NOT FOUND THEN
            -- Cleanup is kept: the next charge then has the room it freed.
            v_full := TRUE;
            v_allowed := FALSE;
            DELETE FROM request_budgets WHERE key_hash = ANY (v_created);
            v_delta := -v_pruned;
        ELSE
            v_delta := 0;
        END IF;
    END IF;
    IF v_delta <> 0 THEN
        UPDATE request_budget_capacity SET counters = counters + v_delta WHERE id = 1;
    END IF;
    IF v_allowed THEN
        UPDATE request_budgets b SET used = c.used + 1, resets_at = c.reset
        FROM unnest(p_keys, v_used, v_reset) AS c (key_hash, used, reset)
        WHERE b.key_hash = c.key_hash;
    END IF;
    RETURN QUERY
        SELECT CASE WHEN v_full THEN 'full' WHEN v_allowed THEN 'allowed' ELSE 'refused' END,
            c.used, c.reset
        FROM unnest(v_used, v_reset) WITH ORDINALITY AS c (used, reset, o)
        ORDER BY c.o;
END
$$;
-- +down
DROP FUNCTION request_budget_take(TEXT[], BIGINT[], BIGINT[], BIGINT, BIGINT);
DROP TABLE request_budget_capacity;
CREATE TABLE request_budget_guard (
    id BIGINT PRIMARY KEY CHECK (id = 1)
);
INSERT INTO request_budget_guard (id) VALUES (1);
