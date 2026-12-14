-- +up
ALTER TABLE stream_snapshots ADD COLUMN stream_id TEXT NOT NULL DEFAULT '';
ALTER TABLE stream_snapshots ADD COLUMN sequence_id TEXT NOT NULL DEFAULT '';
ALTER TABLE stream_snapshots ADD COLUMN receipt TEXT NOT NULL DEFAULT '';
-- +down
ALTER TABLE stream_snapshots DROP COLUMN receipt;
ALTER TABLE stream_snapshots DROP COLUMN sequence_id;
ALTER TABLE stream_snapshots DROP COLUMN stream_id;
