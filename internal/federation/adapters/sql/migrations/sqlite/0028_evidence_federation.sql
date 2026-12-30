-- Evidence in federated repositories (P23 LIFE-02, #2784).
--
-- keep_evidence marks a tombstone whose deletion left the item's evidence
-- where it was: a push over a Docker tag removes the tag's old files and
-- keeps what was attested about them. The change that carried the mark is
-- pruned with the outbox, so the stamp keeps it for a member that catches
-- up by a full synchronisation, and the snapshot entry carries it there.
--
-- snapshot_pass is which pass over the snapshot a full synchronisation is
-- in. A repository's evidence is applied after everything else and removed
-- last, so its run walks the snapshot three times and must resume in the
-- pass it stopped in; 0 is a run that walks it once.
-- +up
ALTER TABLE federation_item_stamps ADD COLUMN keep_evidence BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE stream_snapshot_entries ADD COLUMN keep_evidence BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE full_sync_runs ADD COLUMN snapshot_pass BIGINT NOT NULL DEFAULT 0;
-- +down
ALTER TABLE full_sync_runs DROP COLUMN snapshot_pass;
ALTER TABLE stream_snapshot_entries DROP COLUMN keep_evidence;
ALTER TABLE federation_item_stamps DROP COLUMN keep_evidence;
