-- Usage billing ledger for AI livestream metering.
-- The ledger is append-only and idempotent per upstream source event so retries
-- from Kafka or webhook replay cannot double-charge a tenant.

CREATE TABLE billing_usage_events (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    source_event_id VARCHAR(255) NOT NULL,
    event_type VARCHAR(255) NOT NULL,
    event_version VARCHAR(50) NOT NULL DEFAULT '1.0',
    request_id VARCHAR(255),
    correlation_id VARCHAR(255),
    session_id VARCHAR(255),
    ai_session_id VARCHAR(255),
    ai_job_id VARCHAR(255),
    source VARCHAR(100) NOT NULL DEFAULT 'kafka',
    source_payload_hash CHAR(64) NOT NULL,
    status VARCHAR(50) NOT NULL DEFAULT 'recorded',
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    occurred_at TIMESTAMP WITH TIME ZONE NOT NULL,
    recorded_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT billing_usage_events_source_unique UNIQUE (tenant_id, source_event_id),
    CONSTRAINT billing_usage_events_payload_hash_check CHECK (source_payload_hash ~ '^[0-9a-f]{64}$'),
    CONSTRAINT billing_usage_events_status_check CHECK (status IN ('recorded', 'skipped')),
    CONSTRAINT billing_usage_events_metadata_object_check CHECK (jsonb_typeof(metadata) = 'object')
);

CREATE INDEX idx_billing_usage_events_tenant_time
    ON billing_usage_events (tenant_id, occurred_at DESC);

CREATE INDEX idx_billing_usage_events_request
    ON billing_usage_events (tenant_id, request_id, occurred_at DESC)
    WHERE request_id IS NOT NULL;

CREATE INDEX idx_billing_usage_events_session
    ON billing_usage_events (tenant_id, session_id, occurred_at DESC)
    WHERE session_id IS NOT NULL;

CREATE INDEX idx_billing_usage_events_ai_job
    ON billing_usage_events (tenant_id, ai_job_id, occurred_at DESC)
    WHERE ai_job_id IS NOT NULL;

CREATE TABLE billing_usage_ledger_entries (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    usage_event_id UUID NOT NULL REFERENCES billing_usage_events(id) ON DELETE CASCADE,
    source_event_id VARCHAR(255) NOT NULL,
    usage_type VARCHAR(80) NOT NULL,
    quantity DOUBLE PRECISION NOT NULL,
    unit VARCHAR(40) NOT NULL,
    billable_quantity DOUBLE PRECISION NOT NULL,
    idempotency_key VARCHAR(255) NOT NULL,
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    occurred_at TIMESTAMP WITH TIME ZONE NOT NULL,
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT billing_usage_ledger_quantity_check CHECK (quantity >= 0),
    CONSTRAINT billing_usage_ledger_billable_quantity_check CHECK (billable_quantity >= 0),
    CONSTRAINT billing_usage_ledger_usage_type_check CHECK (
        usage_type IN (
            'tokens',
            'tts_seconds',
            'tts_characters',
            'rtc_participant_seconds',
            'recording_seconds',
            'storage_gb_days',
            'gpu_seconds'
        )
    ),
    CONSTRAINT billing_usage_ledger_metadata_object_check CHECK (jsonb_typeof(metadata) = 'object')
);

CREATE UNIQUE INDEX idx_billing_usage_ledger_idempotency
    ON billing_usage_ledger_entries (tenant_id, idempotency_key);

CREATE INDEX idx_billing_usage_ledger_tenant_type_time
    ON billing_usage_ledger_entries (tenant_id, usage_type, occurred_at DESC);

CREATE INDEX idx_billing_usage_ledger_event
    ON billing_usage_ledger_entries (tenant_id, usage_event_id);

CREATE INDEX idx_billing_usage_ledger_source_event
    ON billing_usage_ledger_entries (tenant_id, source_event_id);

CREATE OR REPLACE FUNCTION prevent_billing_usage_mutation()
RETURNS TRIGGER AS $$
BEGIN
    RAISE EXCEPTION 'billing usage ledger is append-only: % cannot be modified', TG_TABLE_NAME;
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER trg_billing_usage_events_no_update
BEFORE UPDATE ON billing_usage_events
FOR EACH ROW EXECUTE FUNCTION prevent_billing_usage_mutation();

CREATE TRIGGER trg_billing_usage_events_no_delete
BEFORE DELETE ON billing_usage_events
FOR EACH ROW EXECUTE FUNCTION prevent_billing_usage_mutation();

CREATE TRIGGER trg_billing_usage_ledger_no_update
BEFORE UPDATE ON billing_usage_ledger_entries
FOR EACH ROW EXECUTE FUNCTION prevent_billing_usage_mutation();

CREATE TRIGGER trg_billing_usage_ledger_no_delete
BEFORE DELETE ON billing_usage_ledger_entries
FOR EACH ROW EXECUTE FUNCTION prevent_billing_usage_mutation();

ALTER TABLE billing_usage_events ENABLE ROW LEVEL SECURITY;
ALTER TABLE billing_usage_ledger_entries ENABLE ROW LEVEL SECURITY;

CREATE POLICY billing_usage_events_tenant_isolation ON billing_usage_events
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

CREATE POLICY billing_usage_ledger_tenant_isolation ON billing_usage_ledger_entries
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);
