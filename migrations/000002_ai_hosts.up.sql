-- AI host schema: host profiles and versioned runtime configurations.

CREATE TABLE ai_hosts (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    name VARCHAR(255) NOT NULL,
    description TEXT,
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX idx_ai_hosts_tenant_id ON ai_hosts (tenant_id);
CREATE INDEX idx_ai_hosts_tenant_created_at ON ai_hosts (tenant_id, created_at DESC);

CREATE TRIGGER trg_ai_hosts_updated_at
BEFORE UPDATE ON ai_hosts
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

ALTER TABLE ai_hosts ENABLE ROW LEVEL SECURITY;

CREATE POLICY ai_hosts_tenant_isolation ON ai_hosts
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

CREATE TABLE ai_host_configs (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    ai_host_id UUID NOT NULL REFERENCES ai_hosts(id) ON DELETE CASCADE,
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    version INTEGER NOT NULL,
    status VARCHAR(50) NOT NULL DEFAULT 'draft',
    media_profile JSONB NOT NULL DEFAULT '{}'::jsonb,
    prompt_config JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_by UUID REFERENCES users(id),
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE (ai_host_id, version),
    CONSTRAINT ai_host_configs_status_check CHECK (
        status IN ('draft', 'approved', 'active', 'archived')
    )
);

CREATE INDEX idx_ai_host_configs_host_id ON ai_host_configs (ai_host_id);
CREATE INDEX idx_ai_host_configs_tenant_id ON ai_host_configs (tenant_id);
CREATE INDEX idx_ai_host_configs_status ON ai_host_configs (status);
CREATE UNIQUE INDEX idx_ai_host_configs_one_active_per_host
    ON ai_host_configs (ai_host_id)
    WHERE status = 'active';

CREATE TRIGGER trg_ai_host_configs_updated_at
BEFORE UPDATE ON ai_host_configs
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

ALTER TABLE ai_host_configs ENABLE ROW LEVEL SECURITY;

CREATE POLICY ai_host_configs_tenant_isolation ON ai_host_configs
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);
