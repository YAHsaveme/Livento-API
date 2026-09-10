-- Allow platform_webhook_events to store public receiver events from Facebook and YouTube.

ALTER TABLE platform_webhook_events
    DROP CONSTRAINT IF EXISTS platform_webhook_events_platform_check;

ALTER TABLE platform_webhook_events
    ADD CONSTRAINT platform_webhook_events_platform_check
    CHECK (platform IN ('tiktok', 'facebook', 'youtube'));

CREATE INDEX IF NOT EXISTS idx_platform_webhook_events_user_open_id
    ON platform_webhook_events (platform, user_open_id, processed_at DESC);
