-- Server-owned bindings between Livento stream sessions and provider live chats.
-- Public/provider payloads never choose tenant_id or session_id; collectors
-- discover and persist the binding from authenticated platform connections.

CREATE TABLE platform_live_comment_bindings (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    session_id UUID NOT NULL,
    platform_connection_id UUID NOT NULL,
    platform VARCHAR(50) NOT NULL,
    external_account_id VARCHAR(255) NOT NULL,
    connection_revision_at TIMESTAMP WITH TIME ZONE NOT NULL,
    external_live_id VARCHAR(255),
    external_chat_id VARCHAR(255),
    state VARCHAR(32) NOT NULL DEFAULT 'discovering',
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    page_cursor TEXT,
    poll_interval_ms INTEGER NOT NULL DEFAULT 5000,
    next_poll_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    lease_owner VARCHAR(128),
    lease_token UUID,
    lease_until TIMESTAMP WITH TIME ZONE,
    consecutive_failures INTEGER NOT NULL DEFAULT 0,
    last_error_code VARCHAR(128),
    bound_at TIMESTAMP WITH TIME ZONE,
    last_success_at TIMESTAMP WITH TIME ZONE,
    ended_at TIMESTAMP WITH TIME ZONE,
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT platform_live_comment_bindings_session_tenant_fk
        FOREIGN KEY (tenant_id, session_id)
        REFERENCES stream_sessions (tenant_id, id) ON DELETE CASCADE,
    CONSTRAINT platform_live_comment_bindings_connection_tenant_fk
        FOREIGN KEY (tenant_id, platform_connection_id)
        REFERENCES platform_connections (tenant_id, id) ON DELETE RESTRICT,
    CONSTRAINT platform_live_comment_bindings_session_unique
        UNIQUE (tenant_id, session_id, platform),
    CONSTRAINT platform_live_comment_bindings_external_unique
        UNIQUE (tenant_id, platform, platform_connection_id, external_live_id),
    CONSTRAINT platform_live_comment_bindings_platform_check
        CHECK (platform ~ '^[a-z][a-z0-9_]{0,49}$'),
    CONSTRAINT platform_live_comment_bindings_state_check
        CHECK (state IN ('discovering', 'active', 'backoff', 'auth_required', 'ended', 'disabled', 'failed')),
    CONSTRAINT platform_live_comment_bindings_poll_interval_check
        CHECK (poll_interval_ms BETWEEN 1000 AND 600000),
    CONSTRAINT platform_live_comment_bindings_failures_check
        CHECK (consecutive_failures >= 0),
    CONSTRAINT platform_live_comment_bindings_lease_check CHECK (
        (lease_owner IS NULL AND lease_token IS NULL AND lease_until IS NULL)
        OR (lease_owner IS NOT NULL AND lease_token IS NOT NULL AND lease_until IS NOT NULL)
    ),
    CONSTRAINT platform_live_comment_bindings_active_check CHECK (
        state <> 'active'
        OR (external_live_id IS NOT NULL AND external_chat_id IS NOT NULL AND bound_at IS NOT NULL)
    ),
    CONSTRAINT platform_live_comment_bindings_ended_check CHECK (
        state <> 'ended' OR ended_at IS NOT NULL
    )
);

CREATE INDEX idx_platform_live_comment_bindings_due
    ON platform_live_comment_bindings (next_poll_at, created_at)
    WHERE enabled = TRUE AND state IN ('discovering', 'active', 'backoff');

CREATE INDEX idx_platform_live_comment_bindings_session
    ON platform_live_comment_bindings (tenant_id, session_id, updated_at DESC);

CREATE INDEX idx_platform_live_comment_bindings_connection
    ON platform_live_comment_bindings (tenant_id, platform_connection_id, state);

CREATE TRIGGER trg_platform_live_comment_bindings_updated_at
BEFORE UPDATE ON platform_live_comment_bindings
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

ALTER TABLE platform_live_comment_bindings ENABLE ROW LEVEL SECURITY;

CREATE POLICY platform_live_comment_bindings_tenant_isolation
    ON platform_live_comment_bindings
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

COMMENT ON TABLE platform_live_comment_bindings IS
    'Server-owned tenant/session/provider live-chat bindings and resumable collector cursors.';
