-- Platform connections schema: OAuth account links, token lifecycle,
-- stream publish metadata, and optional stream session binding.

CREATE TABLE platform_connections (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    platform VARCHAR(50) NOT NULL,
    external_account_id VARCHAR(255) NOT NULL,
    account_name VARCHAR(255) NOT NULL DEFAULT '',
    account_handle VARCHAR(255),
    account_avatar_url TEXT,
    access_token TEXT,
    refresh_token TEXT,
    token_type VARCHAR(50) NOT NULL DEFAULT 'Bearer',
    scopes TEXT[] NOT NULL DEFAULT ARRAY[]::TEXT[],
    token_expires_at TIMESTAMP WITH TIME ZONE,
    refresh_expires_at TIMESTAMP WITH TIME ZONE,
    last_refreshed_at TIMESTAMP WITH TIME ZONE,
    stream_key TEXT,
    stream_url TEXT,
    status VARCHAR(50) NOT NULL DEFAULT 'active',
    disconnected_at TIMESTAMP WITH TIME ZONE,
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_by VARCHAR(255),
    updated_by VARCHAR(255),
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT platform_connections_platform_check CHECK (
        platform IN ('tiktok', 'youtube', 'facebook', 'twitch', 'custom')
    ),
    CONSTRAINT platform_connections_status_check CHECK (
        status IN ('active', 'disconnected', 'expired')
    ),
    CONSTRAINT platform_connections_token_window_check CHECK (
        refresh_expires_at IS NULL
        OR token_expires_at IS NULL
        OR refresh_expires_at >= token_expires_at
    )
);

CREATE UNIQUE INDEX idx_platform_connections_external
    ON platform_connections (tenant_id, platform, external_account_id);

CREATE INDEX idx_platform_connections_tenant_status
    ON platform_connections (tenant_id, platform, status, updated_at DESC);

CREATE INDEX idx_platform_connections_token_refresh_due
    ON platform_connections (platform, token_expires_at)
    WHERE status = 'active' AND token_expires_at IS NOT NULL;

CREATE INDEX idx_platform_connections_metadata_gin
    ON platform_connections USING GIN (metadata);

CREATE TRIGGER trg_platform_connections_updated_at
BEFORE UPDATE ON platform_connections
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

ALTER TABLE platform_connections ENABLE ROW LEVEL SECURITY;

CREATE POLICY platform_connections_tenant_isolation ON platform_connections
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

-- Keep platform_account_id as the external account identifier used by stream-service.
-- platform_connection_id links a stream to a concrete OAuth connection when available.
ALTER TABLE stream_sessions
    ADD COLUMN platform_connection_id UUID;

ALTER TABLE stream_sessions
    ADD CONSTRAINT stream_sessions_platform_connection_id_fkey
    FOREIGN KEY (platform_connection_id)
    REFERENCES platform_connections(id)
    ON DELETE SET NULL;

CREATE INDEX idx_stream_sessions_platform_connection
    ON stream_sessions (tenant_id, platform_connection_id)
    WHERE platform_connection_id IS NOT NULL;

CREATE INDEX idx_stream_sessions_platform_account
    ON stream_sessions (tenant_id, platform, platform_account_id, scheduled_start_at DESC);
