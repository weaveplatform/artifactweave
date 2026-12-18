-- +up
-- Events a subscription still owes its receiver (OBS-02). id orders one
-- subscription's events: its delivery work sends the lowest first and the
-- next only once that one is delivered or given up. delivery_key is the
-- bus's events.DeliveryKey, unique per subscription, so a redelivered event
-- is not owed twice. event holds the event's facts, so the row outlives the
-- pruned outbox entry it came from.
CREATE TABLE webhook_pending (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    webhook_key  TEXT NOT NULL REFERENCES webhooks (key) ON DELETE CASCADE,
    delivery_key TEXT NOT NULL,
    event_id     TEXT NOT NULL DEFAULT '',
    created_at   BIGINT,
    started_at   BIGINT,
    attempts     INTEGER NOT NULL DEFAULT 0,
    errors       TEXT,
    event        TEXT,
    UNIQUE (webhook_key, delivery_key)
);
CREATE INDEX webhook_pending_order ON webhook_pending (webhook_key, id);

-- A troubleshooting record is one event's handling (OBS-03): its domain,
-- for the caller's authority, its errors and the event as delivered.
ALTER TABLE webhook_deliveries ADD COLUMN domain TEXT NOT NULL DEFAULT '';
ALTER TABLE webhook_deliveries ADD COLUMN errors TEXT;
ALTER TABLE webhook_deliveries ADD COLUMN event TEXT;

-- +down
ALTER TABLE webhook_deliveries DROP COLUMN event;
ALTER TABLE webhook_deliveries DROP COLUMN errors;
ALTER TABLE webhook_deliveries DROP COLUMN domain;
DROP TABLE webhook_pending;
