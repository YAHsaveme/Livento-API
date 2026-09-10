-- Durable canonical comment inbox. Session/account binding and the inbox insert
-- happen in one transaction before any raw moderation event is published.

ALTER TABLE platform_connections
    ADD CONSTRAINT platform_connections_tenant_id_unique UNIQUE (tenant_id, id);

CREATE TABLE platform_comment_inbox (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    session_id UUID NOT NULL,
    platform VARCHAR(50) NOT NULL,
    platform_connection_id UUID,
    external_account_id VARCHAR(255) NOT NULL,
    external_message_id VARCHAR(255) NOT NULL,
    canonical_dedupe_key CHAR(64) NOT NULL,
    content_hash CHAR(64) NOT NULL,
    upstream_event_id VARCHAR(255),
    request_id VARCHAR(255),
    correlation_id VARCHAR(255),
    idempotency_key VARCHAR(255) NOT NULL,
    source VARCHAR(50) NOT NULL,
    author_id VARCHAR(255),
    author_username VARCHAR(255),
    message TEXT NOT NULL,
    normalized_text TEXT NOT NULL,
    language VARCHAR(32),
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    canonical_payload JSONB NOT NULL,
    occurred_at TIMESTAMP WITH TIME ZONE NOT NULL,
    raw_event_id VARCHAR(255) NOT NULL,
    publish_status VARCHAR(20) NOT NULL DEFAULT 'pending',
    publish_attempts INTEGER NOT NULL DEFAULT 0,
    publish_claim_token UUID,
    publish_lease_until TIMESTAMP WITH TIME ZONE,
    last_publish_error VARCHAR(1000),
    published_at TIMESTAMP WITH TIME ZONE,
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT platform_comment_inbox_session_tenant_fk
        FOREIGN KEY (tenant_id, session_id)
        REFERENCES stream_sessions (tenant_id, id) ON DELETE CASCADE,
    CONSTRAINT platform_comment_inbox_connection_tenant_fk
        FOREIGN KEY (tenant_id, platform_connection_id)
        REFERENCES platform_connections (tenant_id, id) ON DELETE RESTRICT,
    CONSTRAINT platform_comment_inbox_external_unique
        UNIQUE (tenant_id, session_id, platform, external_account_id, external_message_id),
    CONSTRAINT platform_comment_inbox_dedupe_unique
        UNIQUE (tenant_id, canonical_dedupe_key),
    CONSTRAINT platform_comment_inbox_platform_check
        CHECK (platform ~ '^[a-z][a-z0-9_]{0,49}$'),
    CONSTRAINT platform_comment_inbox_source_check
        CHECK (source ~ '^[a-z][a-z0-9_]{0,49}$'),
    CONSTRAINT platform_comment_inbox_publish_status_check
        CHECK (publish_status IN ('pending', 'publishing', 'published', 'failed')),
    CONSTRAINT platform_comment_inbox_publish_attempts_check
        CHECK (publish_attempts >= 0),
    CONSTRAINT platform_comment_inbox_publish_claim_check CHECK (
        (publish_status = 'publishing' AND publish_claim_token IS NOT NULL AND publish_lease_until IS NOT NULL)
        OR (publish_status <> 'publishing' AND publish_claim_token IS NULL AND publish_lease_until IS NULL)
    ),
    CONSTRAINT platform_comment_inbox_published_check CHECK (
        (publish_status = 'published' AND published_at IS NOT NULL)
        OR (publish_status <> 'published' AND published_at IS NULL)
    ),
    CONSTRAINT platform_comment_inbox_message_check
        CHECK (length(btrim(message)) > 0 AND length(btrim(normalized_text)) > 0)
);

CREATE INDEX idx_platform_comment_inbox_session_time
    ON platform_comment_inbox (tenant_id, session_id, occurred_at DESC);

CREATE INDEX idx_platform_comment_inbox_publish_pending
    ON platform_comment_inbox (publish_status, publish_lease_until, created_at)
    WHERE published_at IS NULL;

CREATE INDEX idx_platform_comment_inbox_account_time
    ON platform_comment_inbox (tenant_id, platform, external_account_id, occurred_at DESC);

CREATE TRIGGER trg_platform_comment_inbox_updated_at
BEFORE UPDATE ON platform_comment_inbox
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

ALTER TABLE platform_comment_inbox ENABLE ROW LEVEL SECURITY;

CREATE POLICY platform_comment_inbox_tenant_isolation
    ON platform_comment_inbox
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

COMMENT ON TABLE platform_comment_inbox IS
    'Tenant-scoped canonical livestream comments persisted before raw moderation publication.';
