-- Store simulated livestream chat events for testing KOL AI reaction pipelines.

CREATE TABLE stream_chat_events (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    session_id UUID NOT NULL REFERENCES stream_sessions(id) ON DELETE CASCADE,
    platform VARCHAR(50) NOT NULL DEFAULT 'tiktok',
    external_message_id VARCHAR(255),
    user_id VARCHAR(255) NOT NULL,
    username VARCHAR(255) NOT NULL,
    display_name VARCHAR(255),
    avatar_url TEXT,
    message TEXT NOT NULL,
    message_type VARCHAR(50) NOT NULL DEFAULT 'comment',
    language VARCHAR(16),
    sentiment VARCHAR(50) NOT NULL DEFAULT 'neutral',
    priority INTEGER NOT NULL DEFAULT 0,
    is_vip BOOLEAN NOT NULL DEFAULT FALSE,
    is_moderator BOOLEAN NOT NULL DEFAULT FALSE,
    gift_name VARCHAR(255),
    gift_value INTEGER,
    product_id VARCHAR(255),
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    occurred_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    created_by UUID REFERENCES users(id),
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT stream_chat_events_platform_check CHECK (
        platform IN ('tiktok', 'facebook', 'youtube', 'simulator', 'custom')
    ),
    CONSTRAINT stream_chat_events_message_type_check CHECK (
        message_type IN (
            'comment',
            'question',
            'product_interest',
            'purchase_intent',
            'gift',
            'like',
            'follow',
            'share',
            'moderation_flag'
        )
    ),
    CONSTRAINT stream_chat_events_sentiment_check CHECK (
        sentiment IN ('positive', 'neutral', 'negative', 'mixed')
    ),
    CONSTRAINT stream_chat_events_priority_check CHECK (priority BETWEEN 0 AND 100),
    CONSTRAINT stream_chat_events_gift_value_check CHECK (gift_value IS NULL OR gift_value >= 0)
);

CREATE INDEX idx_stream_chat_events_session
    ON stream_chat_events (tenant_id, session_id, occurred_at DESC);

CREATE INDEX idx_stream_chat_events_type
    ON stream_chat_events (tenant_id, session_id, message_type, occurred_at DESC);

CREATE UNIQUE INDEX idx_stream_chat_events_external_message
    ON stream_chat_events (tenant_id, session_id, external_message_id)
    WHERE external_message_id IS NOT NULL;

ALTER TABLE stream_chat_events ENABLE ROW LEVEL SECURITY;

CREATE POLICY stream_chat_events_tenant_isolation ON stream_chat_events
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);
