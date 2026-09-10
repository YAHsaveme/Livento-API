DROP INDEX IF EXISTS idx_stream_sessions_create_idempotency;

ALTER TABLE stream_sessions
    DROP CONSTRAINT IF EXISTS stream_sessions_create_idempotency_pair_check,
    DROP COLUMN IF EXISTS create_request_hash,
    DROP COLUMN IF EXISTS create_idempotency_key;
