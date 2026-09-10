-- Remove columns added to generation_jobs table

DROP INDEX IF EXISTS idx_generation_jobs_session_id;

ALTER TABLE generation_jobs
    DROP COLUMN session_id,
    DROP COLUMN callback_url,
    DROP COLUMN input,
    DROP COLUMN generation_config,
    DROP COLUMN upload_targets,
    DROP COLUMN submitted_at,
    DROP COLUMN completed_at;
