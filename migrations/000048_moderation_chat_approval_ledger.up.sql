-- P0-FB-015: a manual approval of a chat item must publish one durable,
-- idempotent approved event while the comment is still AI-eligible, or record
-- an audited non-delivery. This ledger stores the canonical approved-event
-- payload at gate time, then the decision (same transaction as the queue
-- decision), then the relay result.

ALTER TABLE moderation_queue_events
    DROP CONSTRAINT moderation_queue_events_type_check;
ALTER TABLE moderation_queue_events
    ADD CONSTRAINT moderation_queue_events_type_check CHECK (
        event_type IN ('created', 'updated', 'assigned', 'decision', 'deleted', 'approved_not_delivered')
    );

CREATE TABLE moderation_chat_approvals (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    item_id UUID NOT NULL REFERENCES moderation_queue_items(id) ON DELETE CASCADE,
    session_id UUID NOT NULL,
    approved_event_id VARCHAR(64) NOT NULL,
    correlation_id VARCHAR(255),
    platform VARCHAR(50) NOT NULL,
    platform_account_id VARCHAR(255) NOT NULL DEFAULT '',
    external_session_id VARCHAR(255) NOT NULL DEFAULT '',
    received_at TIMESTAMP WITH TIME ZONE,
    payload JSONB NOT NULL,
    status VARCHAR(20) NOT NULL DEFAULT 'awaiting',
    reason VARCHAR(64),
    attempts INTEGER NOT NULL DEFAULT 0,
    claimed_until TIMESTAMP WITH TIME ZONE,
    last_error TEXT,
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    decided_at TIMESTAMP WITH TIME ZONE,
    published_at TIMESTAMP WITH TIME ZONE,
    updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT moderation_chat_approvals_status_check CHECK (
        status IN ('awaiting', 'pending', 'published', 'not_delivered')
    ),
    CONSTRAINT moderation_chat_approvals_payload_object_check CHECK (jsonb_typeof(payload) = 'object'),
    CONSTRAINT moderation_chat_approvals_reason_check CHECK (
        (status = 'not_delivered') = (reason IS NOT NULL)
    ),
    CONSTRAINT moderation_chat_approvals_item_unique UNIQUE (item_id),
    CONSTRAINT moderation_chat_approvals_event_unique UNIQUE (tenant_id, approved_event_id)
);

CREATE INDEX idx_moderation_chat_approvals_relay
    ON moderation_chat_approvals (created_at)
    WHERE status = 'pending';

CREATE TRIGGER trg_moderation_chat_approvals_updated_at
BEFORE UPDATE ON moderation_chat_approvals
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

ALTER TABLE moderation_chat_approvals ENABLE ROW LEVEL SECURITY;

CREATE POLICY moderation_chat_approvals_tenant_isolation ON moderation_chat_approvals
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);
