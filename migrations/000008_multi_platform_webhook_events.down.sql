DROP INDEX IF EXISTS idx_platform_webhook_events_user_open_id;

ALTER TABLE platform_webhook_events
    DROP CONSTRAINT IF EXISTS platform_webhook_events_platform_check;

ALTER TABLE platform_webhook_events
    ADD CONSTRAINT platform_webhook_events_platform_check
    CHECK (platform IN ('tiktok'));
