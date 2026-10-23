-- No historical timestamps are rewritten. Generic updated_at is not evidence of
-- the terminal transition; legacy pre-live failures fall back to created_at.
SET LOCAL lock_timeout = '5s';
CREATE INDEX IF NOT EXISTS idx_stream_sessions_history_display
 ON stream_sessions (tenant_id, (CASE
 WHEN actual_start_at IS NOT NULL AND status IN ('ended','failed','canceled') THEN COALESCE(actual_end_at,actual_start_at)
 WHEN status IN ('ended','failed','canceled') THEN COALESCE(actual_end_at,created_at)
 WHEN actual_start_at IS NOT NULL THEN actual_start_at
 WHEN status='scheduled' THEN scheduled_start_at
 ELSE created_at END) DESC, id DESC)
 WHERE status <> 'draft';
