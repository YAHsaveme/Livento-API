-- Speed up scheduler timeout sweeps for sessions stuck in transitional states.

CREATE INDEX IF NOT EXISTS idx_stream_sessions_stale_lifecycle
    ON stream_sessions (status, updated_at, priority DESC)
    WHERE status IN ('preparing', 'ending');
