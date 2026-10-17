-- M6: supports the merchant session history (GET /streams/history): one tenant, a time window and newest-first
-- keyset paging over COALESCE(actual_start_at, scheduled_start_at), id. Additive. Drafts are never listed.
CREATE INDEX IF NOT EXISTS idx_stream_sessions_history
    ON stream_sessions (tenant_id, (COALESCE(actual_start_at, scheduled_start_at)) DESC, id DESC)
    WHERE status <> 'draft';
