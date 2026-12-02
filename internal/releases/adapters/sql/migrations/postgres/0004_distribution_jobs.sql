-- +up
-- Distribution trackers and jobs as DIST-05 serves them (decision 0023,
-- "Distribution" and "Tracker status"). A tracker's id is drawn by the
-- source, so the friendly id numbers its version's trackers for people; its
-- priority is the request's base priority, a level from 0 (low) to 2
-- (high) as the jobs' already is. A job keeps the site name the reads name
-- its edge by, the stream it travels on (an edge's status entry finds its
-- job by it), the counters, file errors and files in progress the edge
-- reported, and its general error under the wire's name.
ALTER TABLE distribution_trackers ADD COLUMN friendly_id BIGINT NOT NULL DEFAULT 0;
ALTER TABLE distribution_trackers ADD COLUMN priority INTEGER NOT NULL DEFAULT 1;
ALTER TABLE distribution_trackers ADD COLUMN finished_at BIGINT;
ALTER TABLE distribution_jobs ADD COLUMN site_name TEXT NOT NULL DEFAULT '';
ALTER TABLE distribution_jobs ADD COLUMN stream TEXT COLLATE "C" NOT NULL DEFAULT '';
ALTER TABLE distribution_jobs ADD COLUMN total_files BIGINT NOT NULL DEFAULT 0;
ALTER TABLE distribution_jobs ADD COLUMN total_bytes BIGINT NOT NULL DEFAULT 0;
ALTER TABLE distribution_jobs ADD COLUMN distributed_files BIGINT NOT NULL DEFAULT 0;
ALTER TABLE distribution_jobs ADD COLUMN distributed_bytes BIGINT NOT NULL DEFAULT 0;
ALTER TABLE distribution_jobs ADD COLUMN file_errors TEXT;
ALTER TABLE distribution_jobs ADD COLUMN files_in_progress TEXT;
ALTER TABLE distribution_jobs RENAME COLUMN error TO general_error;
CREATE INDEX distribution_jobs_stream ON distribution_jobs (stream);
-- The lists read newest first by creation, since ids no longer count up.
CREATE INDEX distribution_trackers_created ON distribution_trackers (created_at, friendly_id, id);

-- +down
DROP INDEX distribution_trackers_created;
DROP INDEX distribution_jobs_stream;
ALTER TABLE distribution_jobs RENAME COLUMN general_error TO error;
ALTER TABLE distribution_jobs DROP COLUMN files_in_progress;
ALTER TABLE distribution_jobs DROP COLUMN file_errors;
ALTER TABLE distribution_jobs DROP COLUMN distributed_bytes;
ALTER TABLE distribution_jobs DROP COLUMN distributed_files;
ALTER TABLE distribution_jobs DROP COLUMN total_bytes;
ALTER TABLE distribution_jobs DROP COLUMN total_files;
ALTER TABLE distribution_jobs DROP COLUMN stream;
ALTER TABLE distribution_jobs DROP COLUMN site_name;
ALTER TABLE distribution_trackers DROP COLUMN finished_at;
ALTER TABLE distribution_trackers DROP COLUMN priority;
ALTER TABLE distribution_trackers DROP COLUMN friendly_id;
