-- Bind every provider-created EventSub subscription to exactly one Livento
-- tenant/session. Public callback payloads may prove the provider subscription
-- identity, but can never choose tenant_id or session_id.

ALTER TABLE platform_live_comment_bindings
    ADD COLUMN provider_subscription_id VARCHAR(255),
    ADD COLUMN provider_subscription_type VARCHAR(128),
    ADD COLUMN provider_subscription_status VARCHAR(64),
    ADD COLUMN provider_subscription_registered_at TIMESTAMP WITH TIME ZONE,
    ADD COLUMN provider_subscription_verified_at TIMESTAMP WITH TIME ZONE;

ALTER TABLE platform_live_comment_bindings
    DROP CONSTRAINT platform_live_comment_bindings_active_check;

ALTER TABLE platform_live_comment_bindings
    ADD CONSTRAINT platform_live_comment_bindings_provider_subscription_complete_check CHECK (
        (provider_subscription_id IS NULL
            AND provider_subscription_type IS NULL
            AND provider_subscription_status IS NULL
            AND provider_subscription_registered_at IS NULL
            AND provider_subscription_verified_at IS NULL)
        OR (provider_subscription_id IS NOT NULL
            AND provider_subscription_type IS NOT NULL
            AND provider_subscription_status IS NOT NULL
            AND provider_subscription_registered_at IS NOT NULL)
    ),
    ADD CONSTRAINT platform_live_comment_bindings_provider_subscription_unique
        UNIQUE (platform, provider_subscription_id),
    ADD CONSTRAINT platform_live_comment_bindings_active_check CHECK (
        state <> 'active'
        OR (
            external_live_id IS NOT NULL
            AND external_chat_id IS NOT NULL
            AND bound_at IS NOT NULL
        )
        OR (
            provider_subscription_id IS NOT NULL
            AND provider_subscription_type IS NOT NULL
            AND provider_subscription_verified_at IS NOT NULL
            AND bound_at IS NOT NULL
        )
    );

CREATE INDEX idx_platform_live_comment_bindings_provider_subscription
    ON platform_live_comment_bindings (
        platform,
        provider_subscription_id,
        provider_subscription_type,
        external_account_id
    )
    WHERE provider_subscription_id IS NOT NULL;

CREATE UNIQUE INDEX idx_platform_live_comment_bindings_twitch_active_connection
    ON platform_live_comment_bindings (tenant_id, platform_connection_id)
    WHERE platform = 'twitch' AND enabled = TRUE;

COMMENT ON COLUMN platform_live_comment_bindings.provider_subscription_id IS
    'Provider ID returned to the server when it creates a webhook subscription; never sourced from a tenant-facing request.';
