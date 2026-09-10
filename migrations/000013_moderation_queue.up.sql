-- Moderation queue for operator review of livestream chat, AI output, and
-- platform policy edge cases.

CREATE TABLE moderation_queue_items (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    session_id UUID REFERENCES stream_sessions(id) ON DELETE SET NULL,
    platform VARCHAR(50) NOT NULL DEFAULT 'tiktok',
    source_type VARCHAR(50) NOT NULL,
    source_id VARCHAR(255),
    external_event_id VARCHAR(255),
    idempotency_key VARCHAR(255),
    subject_type VARCHAR(50) NOT NULL,
    subject_id VARCHAR(255),
    author_id VARCHAR(255),
    author_username VARCHAR(255),
    content_text TEXT NOT NULL DEFAULT '',
    content_language VARCHAR(16),
    content_hash CHAR(64) NOT NULL,
    categories JSONB NOT NULL DEFAULT '[]'::jsonb,
    severity VARCHAR(50) NOT NULL DEFAULT 'medium',
    priority INTEGER NOT NULL DEFAULT 50,
    status VARCHAR(50) NOT NULL DEFAULT 'pending',
    risk_score DOUBLE PRECISION,
    policy_reason TEXT,
    reviewer_id VARCHAR(255),
    decision_reason TEXT,
    decision_metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    due_at TIMESTAMP WITH TIME ZONE,
    reviewed_at TIMESTAMP WITH TIME ZONE,
    created_by VARCHAR(255),
    updated_by VARCHAR(255),
    deleted_by VARCHAR(255),
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    deleted_at TIMESTAMP WITH TIME ZONE,
    CONSTRAINT moderation_queue_items_platform_check CHECK (
        platform IN ('tiktok', 'facebook', 'youtube', 'simulator', 'custom')
    ),
    CONSTRAINT moderation_queue_items_source_type_check CHECK (
        source_type IN ('chat_message', 'ai_output', 'platform_webhook', 'operator_report', 'system_policy')
    ),
    CONSTRAINT moderation_queue_items_subject_type_check CHECK (
        subject_type IN ('comment', 'reply', 'script', 'product_claim', 'user', 'stream', 'other')
    ),
    CONSTRAINT moderation_queue_items_severity_check CHECK (
        severity IN ('low', 'medium', 'high', 'critical')
    ),
    CONSTRAINT moderation_queue_items_status_check CHECK (
        status IN ('pending', 'in_review', 'approved', 'rejected', 'blocked', 'escalated', 'resolved', 'cancelled')
    ),
    CONSTRAINT moderation_queue_items_priority_check CHECK (priority BETWEEN 0 AND 100),
    CONSTRAINT moderation_queue_items_risk_score_check CHECK (
        risk_score IS NULL OR (risk_score >= 0 AND risk_score <= 1)
    ),
    CONSTRAINT moderation_queue_items_content_hash_check CHECK (content_hash ~ '^[0-9a-f]{64}$'),
    CONSTRAINT moderation_queue_items_categories_array_check CHECK (jsonb_typeof(categories) = 'array'),
    CONSTRAINT moderation_queue_items_metadata_object_check CHECK (jsonb_typeof(metadata) = 'object'),
    CONSTRAINT moderation_queue_items_decision_metadata_object_check CHECK (jsonb_typeof(decision_metadata) = 'object')
);

CREATE INDEX idx_moderation_queue_status
    ON moderation_queue_items (tenant_id, status, priority DESC, created_at DESC)
    WHERE deleted_at IS NULL;

CREATE INDEX idx_moderation_queue_session
    ON moderation_queue_items (tenant_id, session_id, created_at DESC)
    WHERE session_id IS NOT NULL AND deleted_at IS NULL;

CREATE INDEX idx_moderation_queue_reviewer
    ON moderation_queue_items (tenant_id, reviewer_id, status, updated_at DESC)
    WHERE reviewer_id IS NOT NULL AND deleted_at IS NULL;

CREATE INDEX idx_moderation_queue_due
    ON moderation_queue_items (tenant_id, due_at ASC)
    WHERE due_at IS NOT NULL AND deleted_at IS NULL AND status IN ('pending', 'in_review', 'escalated');

CREATE UNIQUE INDEX idx_moderation_queue_source_unique
    ON moderation_queue_items (tenant_id, source_type, source_id)
    WHERE source_id IS NOT NULL AND deleted_at IS NULL;

CREATE UNIQUE INDEX idx_moderation_queue_idempotency_unique
    ON moderation_queue_items (tenant_id, idempotency_key)
    WHERE idempotency_key IS NOT NULL AND deleted_at IS NULL;

CREATE TRIGGER trg_moderation_queue_items_updated_at
BEFORE UPDATE ON moderation_queue_items
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

ALTER TABLE moderation_queue_items ENABLE ROW LEVEL SECURITY;

CREATE POLICY moderation_queue_items_tenant_isolation ON moderation_queue_items
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

CREATE TABLE moderation_queue_events (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    item_id UUID NOT NULL REFERENCES moderation_queue_items(id) ON DELETE CASCADE,
    event_type VARCHAR(50) NOT NULL,
    from_status VARCHAR(50),
    to_status VARCHAR(50),
    actor_id VARCHAR(255),
    reason TEXT,
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    occurred_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT moderation_queue_events_type_check CHECK (
        event_type IN ('created', 'updated', 'assigned', 'decision', 'deleted')
    ),
    CONSTRAINT moderation_queue_events_from_status_check CHECK (
        from_status IS NULL OR from_status IN ('pending', 'in_review', 'approved', 'rejected', 'blocked', 'escalated', 'resolved', 'cancelled')
    ),
    CONSTRAINT moderation_queue_events_to_status_check CHECK (
        to_status IS NULL OR to_status IN ('pending', 'in_review', 'approved', 'rejected', 'blocked', 'escalated', 'resolved', 'cancelled')
    ),
    CONSTRAINT moderation_queue_events_metadata_object_check CHECK (jsonb_typeof(metadata) = 'object')
);

CREATE INDEX idx_moderation_queue_events_item
    ON moderation_queue_events (tenant_id, item_id, occurred_at ASC);

CREATE INDEX idx_moderation_queue_events_actor
    ON moderation_queue_events (tenant_id, actor_id, occurred_at DESC)
    WHERE actor_id IS NOT NULL;

ALTER TABLE moderation_queue_events ENABLE ROW LEVEL SECURITY;

CREATE POLICY moderation_queue_events_tenant_isolation ON moderation_queue_events
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);
