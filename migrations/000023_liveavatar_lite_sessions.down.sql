DROP POLICY IF EXISTS liveavatar_sessions_tenant_isolation ON liveavatar_sessions;
DROP TRIGGER IF EXISTS trg_liveavatar_sessions_updated_at ON liveavatar_sessions;
DROP TABLE IF EXISTS liveavatar_sessions;
