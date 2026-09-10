-- Replace hard-coded platform allowlists with a constrained extensible identifier.
-- This lets LIVENTO add approved providers without a schema migration per platform.

ALTER TABLE stream_sessions
    DROP CONSTRAINT IF EXISTS stream_sessions_platform_check;
ALTER TABLE stream_sessions
    ADD CONSTRAINT stream_sessions_platform_check
    CHECK (platform ~ '^[a-z][a-z0-9_]{0,49}$');

ALTER TABLE platform_connections
    DROP CONSTRAINT IF EXISTS platform_connections_platform_check;
ALTER TABLE platform_connections
    ADD CONSTRAINT platform_connections_platform_check
    CHECK (platform ~ '^[a-z][a-z0-9_]{0,49}$');

ALTER TABLE platform_webhook_events
    DROP CONSTRAINT IF EXISTS platform_webhook_events_platform_check;
ALTER TABLE platform_webhook_events
    ADD CONSTRAINT platform_webhook_events_platform_check
    CHECK (platform ~ '^[a-z][a-z0-9_]{0,49}$');

ALTER TABLE platform_trade_orders
    DROP CONSTRAINT IF EXISTS platform_trade_orders_platform_check;
ALTER TABLE platform_trade_orders
    ADD CONSTRAINT platform_trade_orders_platform_check
    CHECK (platform ~ '^[a-z][a-z0-9_]{0,49}$');

ALTER TABLE stream_chat_events
    DROP CONSTRAINT IF EXISTS stream_chat_events_platform_check;
ALTER TABLE stream_chat_events
    ADD CONSTRAINT stream_chat_events_platform_check
    CHECK (platform ~ '^[a-z][a-z0-9_]{0,49}$');

ALTER TABLE moderation_queue_items
    DROP CONSTRAINT IF EXISTS moderation_queue_items_platform_check;
ALTER TABLE moderation_queue_items
    ADD CONSTRAINT moderation_queue_items_platform_check
    CHECK (platform ~ '^[a-z][a-z0-9_]{0,49}$');

ALTER TABLE viewer_profiles
    DROP CONSTRAINT IF EXISTS viewer_profiles_platform_check;
ALTER TABLE viewer_profiles
    ADD CONSTRAINT viewer_profiles_platform_check
    CHECK (platform ~ '^[a-z][a-z0-9_]{0,49}$');

CREATE INDEX IF NOT EXISTS idx_platform_connections_active_provider
    ON platform_connections (tenant_id, platform, updated_at DESC)
    WHERE status = 'active';
