DROP INDEX IF EXISTS idx_platform_live_comment_bindings_provider_subscription;
DROP INDEX IF EXISTS idx_platform_live_comment_bindings_twitch_active_connection;

ALTER TABLE platform_live_comment_bindings
    DROP CONSTRAINT IF EXISTS platform_live_comment_bindings_active_check,
    DROP CONSTRAINT IF EXISTS platform_live_comment_bindings_provider_subscription_unique,
    DROP CONSTRAINT IF EXISTS platform_live_comment_bindings_provider_subscription_complete_check;

UPDATE platform_live_comment_bindings
SET state = 'discovering',
    enabled = TRUE,
    bound_at = NULL,
    next_poll_at = CURRENT_TIMESTAMP,
    updated_at = CURRENT_TIMESTAMP
WHERE state = 'active'
  AND external_live_id IS NULL;

ALTER TABLE platform_live_comment_bindings
    DROP COLUMN IF EXISTS provider_subscription_verified_at,
    DROP COLUMN IF EXISTS provider_subscription_registered_at,
    DROP COLUMN IF EXISTS provider_subscription_status,
    DROP COLUMN IF EXISTS provider_subscription_type,
    DROP COLUMN IF EXISTS provider_subscription_id;

ALTER TABLE platform_live_comment_bindings
    ADD CONSTRAINT platform_live_comment_bindings_active_check CHECK (
        state <> 'active'
        OR (external_live_id IS NOT NULL AND external_chat_id IS NOT NULL AND bound_at IS NOT NULL)
    );
