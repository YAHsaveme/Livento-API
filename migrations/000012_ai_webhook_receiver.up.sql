-- AI Runtime webhook receiver store.
-- webhook_events provides durable dedupe/audit. ai_responses stores normalized
-- AI result payloads linked back to ai_requests when possible.

CREATE TABLE webhook_events (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    source VARCHAR(100) NOT NULL,
    event_id VARCHAR(255) NOT NULL,
    event_type VARCHAR(255) NOT NULL,
    event_version VARCHAR(50),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    stream_id VARCHAR(255),
    ai_session_id VARCHAR(255),
    ai_job_id VARCHAR(255),
    request_id VARCHAR(255),
    signature_valid BOOLEAN NOT NULL DEFAULT false,
    signature_header TEXT,
    timestamp_header VARCHAR(64),
    payload_hash CHAR(64) NOT NULL,
    raw_payload JSONB NOT NULL DEFAULT '{}'::jsonb,
    status VARCHAR(50) NOT NULL DEFAULT 'processing',
    attempt_count INTEGER NOT NULL DEFAULT 1,
    locked_until TIMESTAMP WITH TIME ZONE,
    received_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    processed_at TIMESTAMP WITH TIME ZONE,
    failed_at TIMESTAMP WITH TIME ZONE,
    error_message TEXT,
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT webhook_events_status_check CHECK (
        status IN ('processing', 'processed', 'failed')
    ),
    CONSTRAINT webhook_events_payload_hash_check CHECK (payload_hash ~ '^[0-9a-f]{64}$'),
    CONSTRAINT webhook_events_attempt_count_check CHECK (attempt_count >= 1),
    CONSTRAINT webhook_events_source_event_unique UNIQUE (source, event_id)
);

CREATE INDEX idx_webhook_events_tenant_status
    ON webhook_events (tenant_id, source, status, received_at DESC);

CREATE INDEX idx_webhook_events_processing_locks
    ON webhook_events (source, status, locked_until)
    WHERE status = 'processing';

CREATE INDEX idx_webhook_events_ai_job
    ON webhook_events (tenant_id, ai_job_id, received_at DESC)
    WHERE ai_job_id IS NOT NULL;

CREATE INDEX idx_webhook_events_request
    ON webhook_events (tenant_id, request_id, received_at DESC)
    WHERE request_id IS NOT NULL;

CREATE TRIGGER trg_webhook_events_updated_at
BEFORE UPDATE ON webhook_events
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

ALTER TABLE webhook_events ENABLE ROW LEVEL SECURITY;

CREATE POLICY webhook_events_tenant_isolation ON webhook_events
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

CREATE TABLE ai_responses (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    ai_request_id UUID REFERENCES ai_requests(id) ON DELETE SET NULL,
    webhook_event_id UUID REFERENCES webhook_events(id) ON DELETE SET NULL,
    request_id VARCHAR(255),
    ai_job_id VARCHAR(255),
    ai_session_id VARCHAR(255),
    stream_id VARCHAR(255),
    event_id VARCHAR(255) NOT NULL,
    event_type VARCHAR(255) NOT NULL,
    payload JSONB NOT NULL DEFAULT '{}'::jsonb,
    received_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT ai_responses_event_unique UNIQUE (event_id),
    CONSTRAINT ai_responses_payload_object_check CHECK (jsonb_typeof(payload) = 'object')
);

CREATE INDEX idx_ai_responses_tenant_request
    ON ai_responses (tenant_id, request_id, received_at DESC)
    WHERE request_id IS NOT NULL;

CREATE INDEX idx_ai_responses_tenant_job
    ON ai_responses (tenant_id, ai_job_id, received_at DESC)
    WHERE ai_job_id IS NOT NULL;

CREATE INDEX idx_ai_responses_tenant_session
    ON ai_responses (tenant_id, stream_id, received_at DESC)
    WHERE stream_id IS NOT NULL;

CREATE INDEX idx_ai_responses_tenant_event_type
    ON ai_responses (tenant_id, event_type, received_at DESC);

CREATE INDEX idx_ai_responses_request_fk
    ON ai_responses (ai_request_id)
    WHERE ai_request_id IS NOT NULL;

CREATE UNIQUE INDEX idx_ai_responses_webhook_event_unique
    ON ai_responses (webhook_event_id)
    WHERE webhook_event_id IS NOT NULL;

ALTER TABLE ai_responses ENABLE ROW LEVEL SECURITY;

CREATE POLICY ai_responses_tenant_isolation ON ai_responses
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);
