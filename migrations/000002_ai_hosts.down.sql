DROP POLICY IF EXISTS ai_host_configs_tenant_isolation ON ai_host_configs;
DROP TRIGGER IF EXISTS trg_ai_host_configs_updated_at ON ai_host_configs;
DROP TABLE IF EXISTS ai_host_configs;

DROP POLICY IF EXISTS ai_hosts_tenant_isolation ON ai_hosts;
DROP TRIGGER IF EXISTS trg_ai_hosts_updated_at ON ai_hosts;
DROP TABLE IF EXISTS ai_hosts;
