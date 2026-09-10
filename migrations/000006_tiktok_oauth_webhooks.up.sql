-- TikTok webhook/order tracking for platform-connector-service.
-- Core OAuth token columns live in 000004_platform_connections.

CREATE TABLE platform_webhook_events (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    platform VARCHAR(50) NOT NULL,
    dedupe_key VARCHAR(512) NOT NULL,
    event_type VARCHAR(255) NOT NULL,
    user_open_id VARCHAR(255),
    payload JSONB NOT NULL DEFAULT '{}'::jsonb,
    processed_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT platform_webhook_events_platform_check CHECK (platform IN ('tiktok')),
    CONSTRAINT platform_webhook_events_dedupe_unique UNIQUE (platform, dedupe_key)
);

CREATE INDEX idx_platform_webhook_events_processed
    ON platform_webhook_events (platform, processed_at DESC);

ALTER TABLE platform_webhook_events ENABLE ROW LEVEL SECURITY;

CREATE POLICY platform_webhook_events_tenant_bypass ON platform_webhook_events
    USING (true);

CREATE TABLE platform_trade_orders (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID REFERENCES tenants(id) ON DELETE SET NULL,
    platform VARCHAR(50) NOT NULL,
    connection_id UUID REFERENCES platform_connections(id) ON DELETE SET NULL,
    internal_order_id VARCHAR(255) NOT NULL,
    trade_order_id VARCHAR(255),
    status VARCHAR(50) NOT NULL DEFAULT 'PENDING',
    is_sandbox BOOLEAN NOT NULL DEFAULT FALSE,
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    fulfilled_at TIMESTAMP WITH TIME ZONE,
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT platform_trade_orders_platform_check CHECK (platform IN ('tiktok')),
    CONSTRAINT platform_trade_orders_status_check CHECK (
        status IN ('PENDING', 'SUCCESS', 'REFUNDED', 'PARTIAL_REFUND', 'FAILED')
    ),
    CONSTRAINT platform_trade_orders_internal_unique UNIQUE (platform, internal_order_id)
);

CREATE UNIQUE INDEX idx_platform_trade_orders_trade_order
    ON platform_trade_orders (platform, trade_order_id)
    WHERE trade_order_id IS NOT NULL;

CREATE INDEX idx_platform_trade_orders_tenant
    ON platform_trade_orders (tenant_id, status, created_at DESC);

CREATE TRIGGER trg_platform_trade_orders_updated_at
BEFORE UPDATE ON platform_trade_orders
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

ALTER TABLE platform_trade_orders ENABLE ROW LEVEL SECURITY;

CREATE POLICY platform_trade_orders_tenant_isolation ON platform_trade_orders
    USING (tenant_id IS NULL OR tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);
