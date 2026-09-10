DROP POLICY IF EXISTS stream_session_status_events_tenant_isolation ON stream_session_status_events;
DROP TABLE IF EXISTS stream_session_status_events;

DROP POLICY IF EXISTS stream_sessions_tenant_isolation ON stream_sessions;
DROP TRIGGER IF EXISTS trg_stream_sessions_updated_at ON stream_sessions;
DROP TABLE IF EXISTS stream_sessions;
