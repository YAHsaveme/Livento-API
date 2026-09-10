-- Add missing columns to generation_jobs table

ALTER TABLE generation_jobs
    ADD COLUMN session_id UUID REFERENCES stream_sessions(id) ON DELETE SET NULL,
    ADD COLUMN callback_url TEXT,
    ADD COLUMN input JSONB NOT NULL DEFAULT '{}'::jsonb,
    ADD COLUMN generation_config JSONB NOT NULL DEFAULT '{}'::jsonb,
    ADD COLUMN upload_targets JSONB,
    ADD COLUMN submitted_at TIMESTAMP WITH TIME ZONE,
    ADD COLUMN completed_at TIMESTAMP WITH TIME ZONE;

-- Create index on session_id for faster lookups when polling from stream-service
CREATE INDEX idx_generation_jobs_session_id ON generation_jobs (tenant_id, session_id);
