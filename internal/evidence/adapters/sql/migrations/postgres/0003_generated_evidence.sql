-- Evidence the server writes itself (P24 PRO-03, #2847): a record with the
-- flag keeps the verdict it was stored with. Nothing stored before this
-- migration was written by the server.
-- +up
ALTER TABLE evidence_records ADD COLUMN generated BOOLEAN NOT NULL DEFAULT FALSE;
-- +down
ALTER TABLE evidence_records DROP COLUMN generated;
