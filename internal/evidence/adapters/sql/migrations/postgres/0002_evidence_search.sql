-- Evidence search (P23 EVD-04, #2772): the subject's folder and file name,
-- which a search filters by on their own, with their indexes, and the
-- index of the verdict columns that verified is derived from.
--
-- subject_folder is the subject's path up to its last slash, '' at the
-- repository's root, and subject_file what follows it. The store writes
-- both with every record (port.SubjectFolder and port.SubjectFile). The
-- UPDATE gives the records stored before this migration the same values:
-- rtrim with the path's own characters other than the slash removes the
-- file name, in both engines.
--
-- The new columns are COLLATE "C", so PostgreSQL compares them byte by
-- byte, as SQLite and the in-memory store do.
-- +up
ALTER TABLE evidence_records ADD COLUMN subject_folder TEXT COLLATE "C" NOT NULL DEFAULT '';
ALTER TABLE evidence_records ADD COLUMN subject_file TEXT COLLATE "C" NOT NULL DEFAULT '';
UPDATE evidence_records SET
    subject_folder = rtrim(rtrim(subject_path, replace(subject_path, '/', '')), '/'),
    subject_file = substr(subject_path, length(rtrim(subject_path, replace(subject_path, '/', ''))) + 1);
CREATE INDEX evidence_records_folder ON evidence_records (subject_repo, subject_folder, subject_file);
CREATE INDEX evidence_records_file ON evidence_records (subject_repo, subject_file);
CREATE INDEX evidence_verdicts_verified ON evidence_verdicts (signature, reason, key_fingerprint, signer_rule);
-- +down
DROP INDEX evidence_verdicts_verified;
DROP INDEX evidence_records_file;
DROP INDEX evidence_records_folder;
ALTER TABLE evidence_records DROP COLUMN subject_file;
ALTER TABLE evidence_records DROP COLUMN subject_folder;
