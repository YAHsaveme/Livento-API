DROP TRIGGER IF EXISTS trg_stream_sessions_facebook_binding ON stream_sessions;
DROP FUNCTION IF EXISTS enforce_facebook_stream_session_binding();

ALTER TABLE stream_sessions
    DROP CONSTRAINT IF EXISTS stream_sessions_facebook_connection_required,
    DROP CONSTRAINT IF EXISTS stream_sessions_platform_connection_tenant_fk;
