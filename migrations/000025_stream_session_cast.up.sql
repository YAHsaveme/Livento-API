-- Canonical multi-KOL cast for a stream session. StreamSession.ai_host_id and
-- ai_host_config_id remain the denormalized primary presenter projection for
-- backwards-compatible runtime integrations.

CREATE TABLE stream_session_cast_members (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    stream_session_id UUID NOT NULL REFERENCES stream_sessions(id) ON DELETE CASCADE,
    ai_host_id UUID NOT NULL REFERENCES ai_hosts(id) ON DELETE RESTRICT,
    ai_host_config_id UUID NOT NULL REFERENCES ai_host_configs(id) ON DELETE RESTRICT,
    role VARCHAR(20) NOT NULL,
    position SMALLINT NOT NULL,
    created_by VARCHAR(255),
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT stream_session_cast_role_check CHECK (role IN ('primary', 'cohost')),
    CONSTRAINT stream_session_cast_position_check CHECK (position >= 0 AND position < 4),
    CONSTRAINT stream_session_cast_host_unique UNIQUE (tenant_id, stream_session_id, ai_host_id),
    CONSTRAINT stream_session_cast_position_unique UNIQUE (tenant_id, stream_session_id, position)
);

CREATE UNIQUE INDEX idx_stream_session_cast_primary
    ON stream_session_cast_members (tenant_id, stream_session_id)
    WHERE role = 'primary';

CREATE INDEX idx_stream_session_cast_session
    ON stream_session_cast_members (tenant_id, stream_session_id, position);

CREATE INDEX idx_stream_session_cast_host
    ON stream_session_cast_members (tenant_id, ai_host_id, updated_at DESC);

CREATE TRIGGER trg_stream_session_cast_updated_at
BEFORE UPDATE ON stream_session_cast_members
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

ALTER TABLE stream_session_cast_members ENABLE ROW LEVEL SECURITY;

CREATE POLICY stream_session_cast_tenant_isolation ON stream_session_cast_members
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

INSERT INTO stream_session_cast_members (
    tenant_id,
    stream_session_id,
    ai_host_id,
    ai_host_config_id,
    role,
    position,
    created_by,
    created_at,
    updated_at
)
SELECT
    stream.tenant_id,
    stream.id,
    stream.ai_host_id,
    stream.ai_host_config_id,
    'primary',
    0,
    stream.created_by,
    stream.created_at,
    stream.updated_at
FROM stream_sessions AS stream
JOIN ai_hosts AS host
    ON host.id = stream.ai_host_id
    AND host.tenant_id = stream.tenant_id
JOIN ai_host_configs AS config
    ON config.id = stream.ai_host_config_id
    AND config.ai_host_id = host.id
    AND config.tenant_id = stream.tenant_id;
