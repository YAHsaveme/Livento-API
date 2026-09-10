DROP POLICY IF EXISTS ai_runtime_sessions_tenant_isolation ON ai_runtime_sessions;
ALTER TABLE IF EXISTS ai_runtime_sessions DISABLE ROW LEVEL SECURITY;
DROP TRIGGER IF EXISTS trg_ai_runtime_sessions_updated_at ON ai_runtime_sessions;
DROP TABLE IF EXISTS ai_runtime_sessions;

DROP POLICY IF EXISTS ai_runtime_avatars_tenant_isolation ON ai_runtime_avatars;
ALTER TABLE IF EXISTS ai_runtime_avatars DISABLE ROW LEVEL SECURITY;
DROP TRIGGER IF EXISTS trg_ai_runtime_avatars_updated_at ON ai_runtime_avatars;
DROP TABLE IF EXISTS ai_runtime_avatars;
