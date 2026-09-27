-- Canonical, server-owned Facebook Live lifecycle binding. The reservation row
-- exists before a Graph create request so a lost response cannot create a
-- second Live Video on retry.

CREATE TABLE facebook_live_bindings (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    session_id UUID NOT NULL,
    platform_connection_id UUID NOT NULL,
    page_id VARCHAR(255) NOT NULL,
    external_session_id VARCHAR(255),
    destination_id UUID REFERENCES platform_broadcast_destinations(id) ON DELETE RESTRICT,
    provider_status VARCHAR(128) NOT NULL DEFAULT '',
    state VARCHAR(40) NOT NULL DEFAULT 'creating',
    correlation_id UUID NOT NULL DEFAULT gen_random_uuid(),
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT facebook_live_bindings_session_tenant_fk
        FOREIGN KEY (tenant_id, session_id)
        REFERENCES stream_sessions (tenant_id, id) ON DELETE CASCADE,
    CONSTRAINT facebook_live_bindings_connection_tenant_fk
        FOREIGN KEY (tenant_id, platform_connection_id)
        REFERENCES platform_connections (tenant_id, id) ON DELETE RESTRICT,
    CONSTRAINT facebook_live_bindings_session_unique UNIQUE (tenant_id, session_id),
    CONSTRAINT facebook_live_bindings_external_unique UNIQUE (tenant_id, platform_connection_id, external_session_id),
    CONSTRAINT facebook_live_bindings_state_check CHECK (
        state IN ('creating', 'bound', 'published', 'ended', 'failed', 'reconciliation_required')
    ),
    CONSTRAINT facebook_live_bindings_complete_state_check CHECK (
        state IN ('creating', 'failed', 'reconciliation_required')
        OR (external_session_id IS NOT NULL AND destination_id IS NOT NULL)
    )
);

CREATE INDEX idx_facebook_live_bindings_connection
    ON facebook_live_bindings (tenant_id, platform_connection_id, state);

CREATE TRIGGER trg_facebook_live_bindings_updated_at
BEFORE UPDATE ON facebook_live_bindings
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

ALTER TABLE facebook_live_bindings ENABLE ROW LEVEL SECURITY;

CREATE POLICY facebook_live_bindings_tenant_isolation ON facebook_live_bindings
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

COMMENT ON TABLE facebook_live_bindings IS
    'Exactly-one server-owned Facebook Live Video binding and encrypted destination reference per Livento execution.';
