-- Revocable, session-scoped capabilities for desktop comment companions.
-- Only a SHA-256 digest is persisted; the bearer credential is returned once
-- at creation time and can never be recovered from the database.

CREATE TABLE platform_comment_relay_grants (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    session_id UUID NOT NULL,
    token_hash CHAR(64) NOT NULL,
    label VARCHAR(120) NOT NULL,
    created_by VARCHAR(255) NOT NULL,
    expires_at TIMESTAMP WITH TIME ZONE NOT NULL,
    last_seen_at TIMESTAMP WITH TIME ZONE,
    last_message_at TIMESTAMP WITH TIME ZONE,
    message_count BIGINT NOT NULL DEFAULT 0,
    revoked_at TIMESTAMP WITH TIME ZONE,
    revoked_by VARCHAR(255),
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT platform_comment_relay_grants_session_tenant_fk
        FOREIGN KEY (tenant_id, session_id)
        REFERENCES stream_sessions (tenant_id, id) ON DELETE CASCADE,
    CONSTRAINT platform_comment_relay_grants_token_hash_unique UNIQUE (token_hash),
    CONSTRAINT platform_comment_relay_grants_token_hash_check
        CHECK (token_hash ~ '^[0-9a-f]{64}$'),
    CONSTRAINT platform_comment_relay_grants_label_check
        CHECK (length(btrim(label)) BETWEEN 1 AND 120),
    CONSTRAINT platform_comment_relay_grants_expiry_check
        CHECK (expires_at > created_at),
    CONSTRAINT platform_comment_relay_grants_message_count_check
        CHECK (message_count >= 0),
    CONSTRAINT platform_comment_relay_grants_revocation_check CHECK (
        (revoked_at IS NULL AND revoked_by IS NULL)
        OR (revoked_at IS NOT NULL AND revoked_by IS NOT NULL)
    )
);

CREATE INDEX idx_platform_comment_relay_grants_session_active
    ON platform_comment_relay_grants (tenant_id, session_id, expires_at DESC)
    WHERE revoked_at IS NULL;

CREATE INDEX idx_platform_comment_relay_grants_expiry
    ON platform_comment_relay_grants (expires_at)
    WHERE revoked_at IS NULL;

CREATE TRIGGER trg_platform_comment_relay_grants_updated_at
BEFORE UPDATE ON platform_comment_relay_grants
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

ALTER TABLE platform_comment_relay_grants ENABLE ROW LEVEL SECURITY;

CREATE POLICY platform_comment_relay_grants_tenant_isolation
    ON platform_comment_relay_grants
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

COMMENT ON TABLE platform_comment_relay_grants IS
    'Hash-at-rest, revocable capabilities for tenant/session-scoped desktop comment relays.';
