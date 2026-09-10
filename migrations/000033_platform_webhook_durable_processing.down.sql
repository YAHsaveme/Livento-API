DROP POLICY IF EXISTS platform_webhook_events_tenant_isolation
    ON platform_webhook_events;

CREATE POLICY platform_webhook_events_tenant_bypass ON platform_webhook_events
    USING (true);

DROP TRIGGER IF EXISTS trg_platform_webhook_events_updated_at
    ON platform_webhook_events;

DROP INDEX IF EXISTS idx_platform_webhook_events_subscription;
DROP INDEX IF EXISTS idx_platform_webhook_events_tenant_received;
DROP INDEX IF EXISTS idx_platform_webhook_events_processing_due;

ALTER TABLE platform_webhook_events
    DROP CONSTRAINT IF EXISTS platform_webhook_events_processed_check,
    DROP CONSTRAINT IF EXISTS platform_webhook_events_processing_claim_check,
    DROP CONSTRAINT IF EXISTS platform_webhook_events_processing_attempts_check,
    DROP CONSTRAINT IF EXISTS platform_webhook_events_processing_status_check,
    DROP CONSTRAINT IF EXISTS platform_webhook_events_connection_owner_check,
    DROP CONSTRAINT IF EXISTS platform_webhook_events_connection_tenant_fk,
    DROP CONSTRAINT IF EXISTS platform_webhook_events_tenant_fk;

UPDATE platform_webhook_events
SET processed_at = COALESCE(processed_at, received_at, CURRENT_TIMESTAMP)
WHERE processed_at IS NULL;

ALTER TABLE platform_webhook_events
    ALTER COLUMN processed_at SET DEFAULT CURRENT_TIMESTAMP,
    ALTER COLUMN processed_at SET NOT NULL;

ALTER TABLE platform_webhook_events
    DROP COLUMN IF EXISTS updated_at,
    DROP COLUMN IF EXISTS last_processing_error,
    DROP COLUMN IF EXISTS next_attempt_at,
    DROP COLUMN IF EXISTS processing_lease_until,
    DROP COLUMN IF EXISTS processing_claim_token,
    DROP COLUMN IF EXISTS processing_attempts,
    DROP COLUMN IF EXISTS processing_status,
    DROP COLUMN IF EXISTS received_at,
    DROP COLUMN IF EXISTS provider_subscription_id,
    DROP COLUMN IF EXISTS platform_connection_id,
    DROP COLUMN IF EXISTS tenant_id;

COMMENT ON TABLE platform_webhook_events IS NULL;
