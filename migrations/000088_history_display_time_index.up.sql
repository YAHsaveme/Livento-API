-- The keyset/filter clock is stable for a session's whole life (start is set once; never-live sessions use creation).
-- The shown time (display_at) is computed in the query and needs no index. No historical data is rewritten.
SET LOCAL lock_timeout = '5s';
CREATE INDEX IF NOT EXISTS idx_stream_sessions_history_display
 ON stream_sessions (tenant_id, (COALESCE(actual_start_at, created_at)) DESC, id DESC)
 WHERE status <> 'draft';
