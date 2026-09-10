-- Livento-owned mappings for the external AI livestream runtime.
--
-- The AI runtime remains a provider service. These tables keep tenant ownership,
-- idempotency, lifecycle state, and stream/avatar mappings inside Livento. Runtime
-- access tokens and LiveKit client tokens are deliberately never persisted.

CREATE TABLE ai_runtime_avatars (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    ai_host_id UUID NOT NULL REFERENCES ai_hosts(id) ON DELETE CASCADE,
    ai_host_config_id UUID REFERENCES ai_host_configs(id) ON DELETE SET NULL,
    runtime_avatar_id VARCHAR(255) NOT NULL,
    scope VARCHAR(20) NOT NULL DEFAULT 'half',
    ref_photo_url TEXT,
    voice VARCHAR(255),
    status VARCHAR(50) NOT NULL DEFAULT 'ready',
    created_by VARCHAR(255),
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    deleted_at TIMESTAMP WITH TIME ZONE,
    CONSTRAINT ai_runtime_avatars_scope_check CHECK (scope IN ('half', 'full')),
    CONSTRAINT ai_runtime_avatars_status_check CHECK (
        status IN ('creating', 'ready', 'updating', 'deleting', 'deleted', 'failed')
    ),
    CONSTRAINT ai_runtime_avatars_tenant_runtime_unique
        UNIQUE (tenant_id, runtime_avatar_id)
);

CREATE INDEX idx_ai_runtime_avatars_tenant_host
    ON ai_runtime_avatars (tenant_id, ai_host_id, created_at DESC)
    WHERE deleted_at IS NULL;

CREATE TRIGGER trg_ai_runtime_avatars_updated_at
BEFORE UPDATE ON ai_runtime_avatars
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

ALTER TABLE ai_runtime_avatars ENABLE ROW LEVEL SECURITY;

CREATE POLICY ai_runtime_avatars_tenant_isolation ON ai_runtime_avatars
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

CREATE TABLE ai_runtime_sessions (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    stream_session_id UUID NOT NULL REFERENCES stream_sessions(id) ON DELETE CASCADE,
    ai_host_id UUID NOT NULL REFERENCES ai_hosts(id) ON DELETE RESTRICT,
    ai_host_config_id UUID NOT NULL REFERENCES ai_host_configs(id) ON DELETE RESTRICT,
    runtime_avatar_mapping_id UUID REFERENCES ai_runtime_avatars(id) ON DELETE SET NULL,
    runtime_avatar_id VARCHAR(255),
    runtime_session_id VARCHAR(255),
    idempotency_key VARCHAR(512) NOT NULL,
    request_hash CHAR(64) NOT NULL,
    status VARCHAR(50) NOT NULL DEFAULT 'starting',
    mode VARCHAR(50),
    livekit_url TEXT,
    last_error TEXT,
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_by VARCHAR(255),
    started_at TIMESTAMP WITH TIME ZONE,
    stopped_at TIMESTAMP WITH TIME ZONE,
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT ai_runtime_sessions_status_check CHECK (
        status IN ('starting', 'active', 'stopping', 'stopped', 'failed')
    ),
    CONSTRAINT ai_runtime_sessions_request_hash_check CHECK (
        request_hash ~ '^[0-9a-f]{64}$'
    ),
    CONSTRAINT ai_runtime_sessions_stream_unique UNIQUE (tenant_id, stream_session_id),
    CONSTRAINT ai_runtime_sessions_idempotency_unique UNIQUE (tenant_id, idempotency_key)
);

CREATE UNIQUE INDEX idx_ai_runtime_sessions_runtime_id
    ON ai_runtime_sessions (runtime_session_id)
    WHERE runtime_session_id IS NOT NULL;

CREATE INDEX idx_ai_runtime_sessions_tenant_status
    ON ai_runtime_sessions (tenant_id, status, updated_at DESC);

CREATE INDEX idx_ai_runtime_sessions_active_stream
    ON ai_runtime_sessions (stream_session_id)
    WHERE status = 'active';

CREATE TRIGGER trg_ai_runtime_sessions_updated_at
BEFORE UPDATE ON ai_runtime_sessions
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

ALTER TABLE ai_runtime_sessions ENABLE ROW LEVEL SECURITY;

CREATE POLICY ai_runtime_sessions_tenant_isolation ON ai_runtime_sessions
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);
