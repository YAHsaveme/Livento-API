CREATE TABLE customer_feedback (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    category TEXT NOT NULL,
    rating SMALLINT,
    message TEXT NOT NULL,
    allow_follow_up BOOLEAN NOT NULL DEFAULT FALSE,
    status TEXT NOT NULL DEFAULT 'new',
    source TEXT NOT NULL DEFAULT 'studio',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT customer_feedback_category_check
        CHECK (category IN ('product', 'livestream', 'ai_quality', 'billing', 'usability', 'support', 'other')),
    CONSTRAINT customer_feedback_rating_check
        CHECK (rating IS NULL OR rating BETWEEN 1 AND 5),
    CONSTRAINT customer_feedback_message_check
        CHECK (character_length(btrim(message)) BETWEEN 2 AND 4000),
    CONSTRAINT customer_feedback_status_check
        CHECK (status IN ('new', 'reviewed', 'closed')),
    CONSTRAINT customer_feedback_source_check
        CHECK (source IN ('studio'))
);

CREATE INDEX idx_customer_feedback_tenant_created ON customer_feedback (tenant_id, created_at DESC);
CREATE INDEX idx_customer_feedback_user_created ON customer_feedback (user_id, created_at DESC);
CREATE INDEX idx_customer_feedback_status_created ON customer_feedback (status, created_at DESC);