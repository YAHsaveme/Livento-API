DROP INDEX IF EXISTS idx_platform_connections_active_provider;

ALTER TABLE viewer_profiles DROP CONSTRAINT IF EXISTS viewer_profiles_platform_check;
ALTER TABLE viewer_profiles ADD CONSTRAINT viewer_profiles_platform_check
    CHECK (platform IN ('tiktok', 'facebook', 'youtube', 'simulator', 'custom')) NOT VALID;

ALTER TABLE moderation_queue_items DROP CONSTRAINT IF EXISTS moderation_queue_items_platform_check;
ALTER TABLE moderation_queue_items ADD CONSTRAINT moderation_queue_items_platform_check
    CHECK (platform IN ('tiktok', 'facebook', 'youtube', 'simulator', 'custom')) NOT VALID;

ALTER TABLE stream_chat_events DROP CONSTRAINT IF EXISTS stream_chat_events_platform_check;
ALTER TABLE stream_chat_events ADD CONSTRAINT stream_chat_events_platform_check
    CHECK (platform IN ('tiktok', 'facebook', 'youtube', 'simulator', 'custom')) NOT VALID;

ALTER TABLE platform_trade_orders DROP CONSTRAINT IF EXISTS platform_trade_orders_platform_check;
ALTER TABLE platform_trade_orders ADD CONSTRAINT platform_trade_orders_platform_check
    CHECK (platform IN ('tiktok')) NOT VALID;

ALTER TABLE platform_webhook_events DROP CONSTRAINT IF EXISTS platform_webhook_events_platform_check;
ALTER TABLE platform_webhook_events ADD CONSTRAINT platform_webhook_events_platform_check
    CHECK (platform IN ('tiktok', 'facebook', 'youtube')) NOT VALID;

ALTER TABLE platform_connections DROP CONSTRAINT IF EXISTS platform_connections_platform_check;
ALTER TABLE platform_connections ADD CONSTRAINT platform_connections_platform_check
    CHECK (platform IN ('tiktok', 'youtube', 'facebook', 'twitch', 'custom')) NOT VALID;

ALTER TABLE stream_sessions DROP CONSTRAINT IF EXISTS stream_sessions_platform_check;
ALTER TABLE stream_sessions ADD CONSTRAINT stream_sessions_platform_check
    CHECK (platform IN ('tiktok')) NOT VALID;
