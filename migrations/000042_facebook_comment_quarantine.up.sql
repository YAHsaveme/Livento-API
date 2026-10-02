-- Invalid Facebook provider times (and comments canonical intake can never
-- accept: over-limit text, conflicting identity; message kept as a <=256 char
-- prefix) are durable non-delivery evidence. They are
-- intentionally separate from platform_comment_inbox so they cannot be
-- mistaken for canonical moderation input or receive a generated timestamp.

CREATE TABLE facebook_comment_quarantine (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    session_id UUID NOT NULL,
    binding_id UUID NOT NULL REFERENCES platform_live_comment_bindings(id) ON DELETE CASCADE,
    platform_connection_id UUID NOT NULL,
    external_account_id VARCHAR(255) NOT NULL,
    external_live_id VARCHAR(255) NOT NULL,
    source_comment_id VARCHAR(255) NOT NULL,
    author_id VARCHAR(255),
    author_name VARCHAR(255),
    message TEXT NOT NULL,
    provider_created_time TEXT NOT NULL DEFAULT '',
    reason VARCHAR(64) NOT NULL,
    content_hash CHAR(64) NOT NULL,
    observed_at TIMESTAMP WITH TIME ZONE NOT NULL,
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT facebook_comment_quarantine_session_tenant_fk
        FOREIGN KEY (tenant_id, session_id)
        REFERENCES stream_sessions (tenant_id, id) ON DELETE CASCADE,
    CONSTRAINT facebook_comment_quarantine_connection_tenant_fk
        FOREIGN KEY (tenant_id, platform_connection_id)
        REFERENCES platform_connections (tenant_id, id) ON DELETE RESTRICT,
    CONSTRAINT facebook_comment_quarantine_identity_unique
        UNIQUE (tenant_id, binding_id, source_comment_id),
    CONSTRAINT facebook_comment_quarantine_reason_check
        CHECK (reason IN (
            'facebook_created_time_missing', 'facebook_created_time_invalid',
            'facebook_comment_over_limit', 'facebook_comment_identity_conflict'
        )),
    CONSTRAINT facebook_comment_quarantine_message_check
        CHECK (length(btrim(source_comment_id)) > 0 AND length(btrim(message)) > 0),
    CONSTRAINT facebook_comment_quarantine_time_check
        CHECK (
            (reason = 'facebook_created_time_missing' AND provider_created_time = '')
            OR (reason = 'facebook_created_time_invalid' AND length(btrim(provider_created_time)) > 0)
            OR (reason IN ('facebook_comment_over_limit', 'facebook_comment_identity_conflict')
                AND char_length(message) <= 256)
        )
);

CREATE INDEX idx_facebook_comment_quarantine_binding_observed
    ON facebook_comment_quarantine (tenant_id, binding_id, observed_at DESC);

ALTER TABLE facebook_comment_quarantine ENABLE ROW LEVEL SECURITY;

CREATE POLICY facebook_comment_quarantine_tenant_isolation
    ON facebook_comment_quarantine
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

COMMENT ON TABLE facebook_comment_quarantine IS
    'Lease-fenced non-delivery evidence for Facebook Graph comments with missing or malformed provider created_time.';
