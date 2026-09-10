-- Customer acquisition, support conversations, real service plans and payment state.
-- No commercial plan is seeded here: production prices must be approved by LIVENTO.

CREATE TABLE service_plans (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    code VARCHAR(50) UNIQUE NOT NULL,
    name VARCHAR(120) NOT NULL,
    description VARCHAR(500) NOT NULL DEFAULT '',
    amount_vnd BIGINT NOT NULL CHECK (amount_vnd >= 0),
    billing_period_months SMALLINT NOT NULL CHECK (billing_period_months BETWEEN 1 AND 36),
    features JSONB NOT NULL DEFAULT '[]'::jsonb CHECK (jsonb_typeof(features) = 'array'),
    is_active BOOLEAN NOT NULL DEFAULT FALSE,
    is_featured BOOLEAN NOT NULL DEFAULT FALSE,
    checkout_enabled BOOLEAN NOT NULL DEFAULT FALSE,
    sort_order INTEGER NOT NULL DEFAULT 100,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT service_plans_code_format CHECK (code ~ '^[a-z][a-z0-9_-]{1,49}$'),
    CONSTRAINT service_plans_checkout_amount CHECK (NOT checkout_enabled OR amount_vnd >= 1000)
);

CREATE TRIGGER trg_service_plans_updated_at
BEFORE UPDATE ON service_plans
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE INDEX idx_service_plans_public
    ON service_plans (sort_order, amount_vnd)
    WHERE is_active = TRUE;

CREATE TABLE customer_inquiries (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID REFERENCES users(id) ON DELETE SET NULL,
    full_name VARCHAR(120) NOT NULL,
    email VARCHAR(254) NOT NULL,
    phone VARCHAR(24) NOT NULL DEFAULT '',
    company VARCHAR(160) NOT NULL DEFAULT '',
    topic VARCHAR(120) NOT NULL,
    message TEXT NOT NULL,
    source VARCHAR(30) NOT NULL DEFAULT 'website',
    status VARCHAR(30) NOT NULL DEFAULT 'new',
    assigned_to UUID REFERENCES users(id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT customer_inquiries_source_check CHECK (source IN ('website', 'pricing', 'chat')),
    CONSTRAINT customer_inquiries_status_check CHECK (status IN ('new', 'contacted', 'qualified', 'closed', 'spam'))
);

CREATE TRIGGER trg_customer_inquiries_updated_at
BEFORE UPDATE ON customer_inquiries
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE INDEX idx_customer_inquiries_queue ON customer_inquiries (status, created_at DESC);
CREATE INDEX idx_customer_inquiries_email ON customer_inquiries (lower(email), created_at DESC);

CREATE TABLE support_conversations (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID REFERENCES users(id) ON DELETE SET NULL,
    guest_token_hash BYTEA NOT NULL,
    full_name VARCHAR(120) NOT NULL DEFAULT '',
    email VARCHAR(254) NOT NULL DEFAULT '',
    status VARCHAR(30) NOT NULL DEFAULT 'open',
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT support_conversations_status_check CHECK (status IN ('open', 'waiting_agent', 'resolved', 'closed'))
);

CREATE TRIGGER trg_support_conversations_updated_at
BEFORE UPDATE ON support_conversations
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE INDEX idx_support_conversations_queue ON support_conversations (status, updated_at DESC);
CREATE INDEX idx_support_conversations_user ON support_conversations (user_id, created_at DESC) WHERE user_id IS NOT NULL;

CREATE TABLE support_messages (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    conversation_id UUID NOT NULL REFERENCES support_conversations(id) ON DELETE CASCADE,
    role VARCHAR(20) NOT NULL,
    content TEXT NOT NULL,
    provider VARCHAR(50) NOT NULL DEFAULT '',
    model VARCHAR(100) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT support_messages_role_check CHECK (role IN ('customer', 'assistant', 'agent', 'system')),
    CONSTRAINT support_messages_content_length CHECK (char_length(content) BETWEEN 1 AND 8000)
);

CREATE INDEX idx_support_messages_timeline ON support_messages (conversation_id, created_at);

CREATE TABLE payment_orders (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE RESTRICT,
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
    plan_id UUID NOT NULL REFERENCES service_plans(id) ON DELETE RESTRICT,
    provider VARCHAR(30) NOT NULL,
    provider_order_id VARCHAR(80) NOT NULL,
    provider_transaction_id VARCHAR(120),
    idempotency_key VARCHAR(128) NOT NULL,
    amount_vnd BIGINT NOT NULL CHECK (amount_vnd >= 1000),
    currency CHAR(3) NOT NULL DEFAULT 'VND',
    status VARCHAR(30) NOT NULL DEFAULT 'pending',
    checkout_url TEXT,
    expires_at TIMESTAMPTZ NOT NULL,
    paid_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE (provider, provider_order_id),
    UNIQUE (tenant_id, idempotency_key),
    CONSTRAINT payment_orders_provider_check CHECK (provider IN ('momo')),
    CONSTRAINT payment_orders_status_check CHECK (status IN ('pending', 'paid', 'failed', 'cancelled', 'expired')),
    CONSTRAINT payment_orders_currency_check CHECK (currency = 'VND')
);

CREATE TRIGGER trg_payment_orders_updated_at
BEFORE UPDATE ON payment_orders
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE INDEX idx_payment_orders_tenant_created ON payment_orders (tenant_id, created_at DESC);
CREATE INDEX idx_payment_orders_pending_expiry ON payment_orders (expires_at) WHERE status = 'pending';

CREATE TABLE payment_webhook_events (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    provider VARCHAR(30) NOT NULL,
    event_key VARCHAR(255) NOT NULL,
    provider_order_id VARCHAR(80) NOT NULL,
    payload JSONB NOT NULL,
    received_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    processed_at TIMESTAMPTZ,
    UNIQUE (provider, event_key)
);

CREATE INDEX idx_payment_webhook_order ON payment_webhook_events (provider, provider_order_id, received_at DESC);

CREATE TABLE customer_subscriptions (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID UNIQUE NOT NULL REFERENCES tenants(id) ON DELETE RESTRICT,
    plan_id UUID NOT NULL REFERENCES service_plans(id) ON DELETE RESTRICT,
    status VARCHAR(30) NOT NULL,
    provider VARCHAR(30) NOT NULL,
    current_period_start TIMESTAMPTZ,
    current_period_end TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT customer_subscriptions_status_check CHECK (status IN ('active', 'past_due', 'cancelled', 'expired')),
    CONSTRAINT customer_subscriptions_period_check CHECK (
        current_period_end IS NULL OR current_period_start IS NULL OR current_period_end > current_period_start
    )
);

CREATE TRIGGER trg_customer_subscriptions_updated_at
BEFORE UPDATE ON customer_subscriptions
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE INDEX idx_customer_subscriptions_active ON customer_subscriptions (tenant_id, current_period_end) WHERE status = 'active';

ALTER TABLE payment_orders ENABLE ROW LEVEL SECURITY;
ALTER TABLE customer_subscriptions ENABLE ROW LEVEL SECURITY;

CREATE POLICY payment_orders_tenant_isolation ON payment_orders
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

CREATE POLICY customer_subscriptions_tenant_isolation ON customer_subscriptions
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);
