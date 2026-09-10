DROP INDEX IF EXISTS idx_stream_sessions_platform_account;
DROP INDEX IF EXISTS idx_stream_sessions_platform_connection;

ALTER TABLE stream_sessions
    DROP CONSTRAINT IF EXISTS stream_sessions_platform_connection_id_fkey;

ALTER TABLE stream_sessions
    DROP COLUMN IF EXISTS platform_connection_id;

DROP POLICY IF EXISTS platform_connections_tenant_isolation ON platform_connections;
DROP TRIGGER IF EXISTS trg_platform_connections_updated_at ON platform_connections;
DROP TABLE IF EXISTS platform_connections;
