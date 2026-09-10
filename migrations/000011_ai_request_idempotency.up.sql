-- AI runtime request idempotency store.
-- Keeps service-to-service calls idempotent even when Kafka/webhooks retry.

CREATE TABLE ai_requests (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    stream_id VARCHAR(255),
    request_id VARCHAR(255) NOT NULL,
    idempotency_key VARCHAR(512) NOT NULL,
    ai_session_id VARCHAR(255),
    ai_job_id VARCHAR(255),
    source_event_id VARCHAR(255),
    event_type VARCHAR(255),
    status VARCHAR(50) NOT NULL DEFAULT 'processing',
    payload_hash CHAR(64) NOT NULL,
    request_payload JSONB NOT NULL DEFAULT '{}'::jsonb,
    response_payload JSONB,
    error_message TEXT,
    attempt_count INTEGER NOT NULL DEFAULT 1,
    locked_until TIMESTAMP WITH TIME ZONE,
    completed_at TIMESTAMP WITH TIME ZONE,
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT ai_requests_status_check CHECK (
        status IN ('processing', 'completed', 'failed', 'skipped')
    ),
    CONSTRAINT ai_requests_payload_hash_check CHECK (payload_hash ~ '^[0-9a-f]{64}$'),
    CONSTRAINT ai_requests_attempt_count_check CHECK (attempt_count >= 1),
    CONSTRAINT ai_requests_idempotency_unique UNIQUE (tenant_id, idempotency_key),
    CONSTRAINT ai_requests_request_unique UNIQUE (tenant_id, request_id)
);

CREATE INDEX idx_ai_requests_tenant_status
    ON ai_requests (tenant_id, status, updated_at DESC);

CREATE INDEX idx_ai_requests_tenant_created
    ON ai_requests (tenant_id, created_at DESC);

CREATE INDEX idx_ai_requests_lock_expiry
    ON ai_requests (status, locked_until)
    WHERE status = 'processing';

CREATE INDEX idx_ai_requests_ai_session
    ON ai_requests (tenant_id, ai_session_id, created_at DESC)
    WHERE ai_session_id IS NOT NULL;

CREATE INDEX idx_ai_requests_source_event
    ON ai_requests (tenant_id, source_event_id)
    WHERE source_event_id IS NOT NULL;

CREATE INDEX idx_ai_requests_ai_job
    ON ai_requests (tenant_id, ai_job_id, created_at DESC)
    WHERE ai_job_id IS NOT NULL;

CREATE TRIGGER trg_ai_requests_updated_at
BEFORE UPDATE ON ai_requests
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

ALTER TABLE ai_requests ENABLE ROW LEVEL SECURITY;

CREATE POLICY ai_requests_tenant_isolation ON ai_requests
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);
