-- Durable, retry-safe processing state for signed provider webhooks.
-- Public callbacks may not choose tenant/session ownership. Ownership is
-- resolved server-side from one active platform connection; ambiguous events
-- remain unowned and cannot enter tenant-scoped comment processing.

ALTER TABLE platform_webhook_events
    ADD COLUMN tenant_id UUID,
    ADD COLUMN platform_connection_id UUID,
    ADD COLUMN provider_subscription_id VARCHAR(255),
    ADD COLUMN received_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    ADD COLUMN processing_status VARCHAR(20) NOT NULL DEFAULT 'pending',
    ADD COLUMN processing_attempts INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN processing_claim_token UUID,
    ADD COLUMN processing_lease_until TIMESTAMP WITH TIME ZONE,
    ADD COLUMN next_attempt_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    ADD COLUMN last_processing_error VARCHAR(1000),
    ADD COLUMN updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP;

-- Rows created before this migration used processed_at as receipt time and
-- were handled under the legacy synchronous contract. Do not replay them.
UPDATE platform_webhook_events
SET received_at = processed_at,
    processing_status = 'processed',
    processing_attempts = 1,
    updated_at = processed_at;

ALTER TABLE platform_webhook_events
    ALTER COLUMN processed_at DROP NOT NULL,
    ALTER COLUMN processed_at DROP DEFAULT;

ALTER TABLE platform_webhook_events
    ADD CONSTRAINT platform_webhook_events_tenant_fk
        FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE,
    ADD CONSTRAINT platform_webhook_events_connection_tenant_fk
        FOREIGN KEY (tenant_id, platform_connection_id)
        REFERENCES platform_connections (tenant_id, id) ON DELETE RESTRICT,
    ADD CONSTRAINT platform_webhook_events_connection_owner_check CHECK (
        platform_connection_id IS NULL OR tenant_id IS NOT NULL
    ),
    ADD CONSTRAINT platform_webhook_events_processing_status_check CHECK (
        processing_status IN ('pending', 'processing', 'processed', 'failed')
    ),
    ADD CONSTRAINT platform_webhook_events_processing_attempts_check
        CHECK (processing_attempts >= 0),
    ADD CONSTRAINT platform_webhook_events_processing_claim_check CHECK (
        (processing_status = 'processing'
            AND processing_claim_token IS NOT NULL
            AND processing_lease_until IS NOT NULL)
        OR (processing_status <> 'processing'
            AND processing_claim_token IS NULL
            AND processing_lease_until IS NULL)
    ),
    ADD CONSTRAINT platform_webhook_events_processed_check CHECK (
        (processing_status = 'processed' AND processed_at IS NOT NULL)
        OR (processing_status <> 'processed' AND processed_at IS NULL)
    );

CREATE INDEX idx_platform_webhook_events_processing_due
    ON platform_webhook_events (next_attempt_at, received_at)
    WHERE processing_status IN ('pending', 'failed', 'processing');

CREATE INDEX idx_platform_webhook_events_tenant_received
    ON platform_webhook_events (tenant_id, platform, received_at DESC)
    WHERE tenant_id IS NOT NULL;

CREATE INDEX idx_platform_webhook_events_subscription
    ON platform_webhook_events (platform, provider_subscription_id, received_at DESC)
    WHERE provider_subscription_id IS NOT NULL;

CREATE TRIGGER trg_platform_webhook_events_updated_at
BEFORE UPDATE ON platform_webhook_events
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

DROP POLICY IF EXISTS platform_webhook_events_tenant_bypass
    ON platform_webhook_events;

CREATE POLICY platform_webhook_events_tenant_isolation
    ON platform_webhook_events
    USING (
        tenant_id IS NOT NULL
        AND tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid
    )
    WITH CHECK (
        tenant_id IS NOT NULL
        AND tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid
    );

COMMENT ON TABLE platform_webhook_events IS
    'Signed provider webhook inbox with server-resolved ownership and retry-safe processing leases.';
