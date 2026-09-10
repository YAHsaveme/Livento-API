-- LiveAvatar LITE session control owned by Livento.
--
-- Provider API keys, session JWTs, WebSocket URLs, LiveKit agent tokens, and
-- LiveKit client tokens are deliberately never persisted. The connector keeps
-- short-lived transport credentials in memory while this table provides the
-- tenant-safe lifecycle/audit projection used by Studio.

CREATE TABLE liveavatar_sessions (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    stream_session_id UUID NOT NULL REFERENCES stream_sessions(id) ON DELETE CASCADE,
    ai_host_id UUID NOT NULL REFERENCES ai_hosts(id) ON DELETE RESTRICT,
    ai_host_config_id UUID NOT NULL REFERENCES ai_host_configs(id) ON DELETE RESTRICT,
    provider_session_id VARCHAR(255),
    provider_avatar_id VARCHAR(255) NOT NULL,
    mode VARCHAR(16) NOT NULL DEFAULT 'LITE',
    transport VARCHAR(32) NOT NULL DEFAULT 'managed_livekit',
    is_sandbox BOOLEAN NOT NULL DEFAULT TRUE,
    idempotency_key VARCHAR(512) NOT NULL,
    request_hash CHAR(64) NOT NULL,
    status VARCHAR(32) NOT NULL DEFAULT 'starting',
    connection_state VARCHAR(32) NOT NULL DEFAULT 'connecting',
    last_event_type VARCHAR(128),
    last_event_at TIMESTAMP WITH TIME ZONE,
    last_error TEXT,
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_by VARCHAR(255),
    started_at TIMESTAMP WITH TIME ZONE,
    stopped_at TIMESTAMP WITH TIME ZONE,
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT liveavatar_sessions_mode_check CHECK (mode = 'LITE'),
    CONSTRAINT liveavatar_sessions_transport_check CHECK (
        transport IN ('managed_livekit', 'livento_livekit')
    ),
    CONSTRAINT liveavatar_sessions_status_check CHECK (
        status IN ('starting', 'active', 'stopping', 'stopped', 'failed')
    ),
    CONSTRAINT liveavatar_sessions_connection_state_check CHECK (
        connection_state IN ('connecting', 'connected', 'closing', 'closed', 'failed')
    ),
    CONSTRAINT liveavatar_sessions_request_hash_check CHECK (
        request_hash ~ '^[0-9a-f]{64}$'
    ),
    CONSTRAINT liveavatar_sessions_idempotency_unique
        UNIQUE (tenant_id, idempotency_key)
);

CREATE UNIQUE INDEX idx_liveavatar_sessions_active_stream
    ON liveavatar_sessions (tenant_id, stream_session_id)
    WHERE status IN ('starting', 'active', 'stopping');

CREATE UNIQUE INDEX idx_liveavatar_sessions_provider_id
    ON liveavatar_sessions (provider_session_id)
    WHERE provider_session_id IS NOT NULL;

CREATE INDEX idx_liveavatar_sessions_tenant_stream
    ON liveavatar_sessions (tenant_id, stream_session_id, created_at DESC);

CREATE INDEX idx_liveavatar_sessions_tenant_status
    ON liveavatar_sessions (tenant_id, status, updated_at DESC);

CREATE TRIGGER trg_liveavatar_sessions_updated_at
BEFORE UPDATE ON liveavatar_sessions
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

ALTER TABLE liveavatar_sessions ENABLE ROW LEVEL SECURITY;

CREATE POLICY liveavatar_sessions_tenant_isolation ON liveavatar_sessions
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);
