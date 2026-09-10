-- Tenant budget governance for AI workloads. Monetary values use NUMERIC(18,6)
-- in USD, matching the service's integer micro-USD representation.

CREATE TABLE budget_policies (
    tenant_id UUID PRIMARY KEY REFERENCES tenants(id) ON DELETE CASCADE,
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    currency CHAR(3) NOT NULL DEFAULT 'USD',
    monthly_limit_usd NUMERIC(18,6) NOT NULL DEFAULT 100.000000,
    downgrade_threshold_bps SMALLINT NOT NULL DEFAULT 8000,
    lock_threshold_bps SMALLINT NOT NULL DEFAULT 10000,
    reservation_ttl_seconds INTEGER NOT NULL DEFAULT 900,
    downgrade_profile JSONB NOT NULL DEFAULT '{
        "disable_video": true,
        "disable_images": true,
        "disable_frames": true,
        "max_resolution": "720p",
        "max_frame_rate": 15,
        "preserve_text": true,
        "preserve_audio": true
    }'::jsonb,
    version BIGINT NOT NULL DEFAULT 1,
    created_by UUID REFERENCES users(id) ON DELETE SET NULL,
    updated_by UUID REFERENCES users(id) ON DELETE SET NULL,
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT budget_policies_currency_check CHECK (currency = 'USD'),
    CONSTRAINT budget_policies_limit_check CHECK (monthly_limit_usd >= 0),
    CONSTRAINT budget_policies_thresholds_check CHECK (
        downgrade_threshold_bps > 0
        AND downgrade_threshold_bps < lock_threshold_bps
        AND lock_threshold_bps <= 10000
    ),
    CONSTRAINT budget_policies_ttl_check CHECK (reservation_ttl_seconds BETWEEN 30 AND 86400),
    CONSTRAINT budget_policies_profile_object_check CHECK (jsonb_typeof(downgrade_profile) = 'object'),
    CONSTRAINT budget_policies_version_check CHECK (version > 0)
);

CREATE TRIGGER trg_budget_policies_updated_at
BEFORE UPDATE ON budget_policies
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE budget_decisions (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    request_id VARCHAR(255) NOT NULL,
    request_fingerprint CHAR(64) NOT NULL,
    workload_type VARCHAR(80) NOT NULL,
    action VARCHAR(20) NOT NULL,
    reason VARCHAR(80) NOT NULL,
    currency CHAR(3) NOT NULL DEFAULT 'USD',
    policy_version BIGINT NOT NULL,
    original_estimated_cost_usd NUMERIC(18,6) NOT NULL,
    effective_estimated_cost_usd NUMERIC(18,6) NOT NULL,
    actual_cost_usd NUMERIC(18,6) NOT NULL,
    reserved_cost_usd NUMERIC(18,6) NOT NULL,
    projected_cost_usd NUMERIC(18,6) NOT NULL,
    remaining_cost_usd NUMERIC(18,6) NOT NULL,
    monthly_limit_usd NUMERIC(18,6) NOT NULL,
    downgrade_threshold_usd NUMERIC(18,6) NOT NULL,
    lock_threshold_usd NUMERIC(18,6) NOT NULL,
    utilization_bps BIGINT NOT NULL,
    period_start TIMESTAMP WITH TIME ZONE NOT NULL,
    period_end TIMESTAMP WITH TIME ZONE NOT NULL,
    downgrade_profile JSONB,
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT budget_decisions_request_unique UNIQUE (tenant_id, request_id),
    CONSTRAINT budget_decisions_action_check CHECK (action IN ('allow', 'downgrade', 'lock')),
    CONSTRAINT budget_decisions_fingerprint_check CHECK (request_fingerprint ~ '^[0-9a-f]{64}$'),
    CONSTRAINT budget_decisions_currency_check CHECK (currency = 'USD'),
    CONSTRAINT budget_decisions_money_check CHECK (
        original_estimated_cost_usd >= 0
        AND effective_estimated_cost_usd >= 0
        AND actual_cost_usd >= 0
        AND reserved_cost_usd >= 0
        AND projected_cost_usd >= 0
        AND remaining_cost_usd >= 0
        AND monthly_limit_usd >= 0
        AND downgrade_threshold_usd >= 0
        AND lock_threshold_usd >= 0
    ),
    CONSTRAINT budget_decisions_profile_object_check CHECK (
        downgrade_profile IS NULL OR jsonb_typeof(downgrade_profile) = 'object'
    ),
    CONSTRAINT budget_decisions_metadata_object_check CHECK (jsonb_typeof(metadata) = 'object')
);

CREATE INDEX idx_budget_decisions_tenant_created
    ON budget_decisions (tenant_id, created_at DESC);

CREATE INDEX idx_budget_decisions_tenant_action
    ON budget_decisions (tenant_id, action, created_at DESC);

CREATE TABLE budget_reservations (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    decision_id UUID NOT NULL REFERENCES budget_decisions(id) ON DELETE CASCADE,
    request_id VARCHAR(255) NOT NULL,
    workload_type VARCHAR(80) NOT NULL,
    original_estimated_cost_usd NUMERIC(18,6) NOT NULL,
    reserved_cost_usd NUMERIC(18,6) NOT NULL,
    currency CHAR(3) NOT NULL DEFAULT 'USD',
    status VARCHAR(20) NOT NULL DEFAULT 'active',
    period_start TIMESTAMP WITH TIME ZONE NOT NULL,
    expires_at TIMESTAMP WITH TIME ZONE NOT NULL,
    committed_at TIMESTAMP WITH TIME ZONE,
    released_at TIMESTAMP WITH TIME ZONE,
    release_reason VARCHAR(255),
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT budget_reservations_request_unique UNIQUE (tenant_id, request_id),
    CONSTRAINT budget_reservations_money_check CHECK (
        original_estimated_cost_usd >= 0 AND reserved_cost_usd >= 0
    ),
    CONSTRAINT budget_reservations_currency_check CHECK (currency = 'USD'),
    CONSTRAINT budget_reservations_status_check CHECK (status IN ('active', 'committed', 'released', 'expired')),
    CONSTRAINT budget_reservations_metadata_object_check CHECK (jsonb_typeof(metadata) = 'object')
);

CREATE INDEX idx_budget_reservations_active_period
    ON budget_reservations (tenant_id, period_start, expires_at)
    WHERE status = 'active';

CREATE TRIGGER trg_budget_reservations_updated_at
BEFORE UPDATE ON budget_reservations
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE budget_cost_events (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    usage_event_id UUID NOT NULL REFERENCES billing_usage_events(id) ON DELETE CASCADE,
    cost_idempotency_key VARCHAR(255) NOT NULL,
    request_id VARCHAR(255),
    amount_usd NUMERIC(18,6) NOT NULL,
    currency CHAR(3) NOT NULL DEFAULT 'USD',
    source VARCHAR(100) NOT NULL,
    occurred_at TIMESTAMP WITH TIME ZONE NOT NULL,
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT budget_cost_events_usage_unique UNIQUE (tenant_id, usage_event_id),
    CONSTRAINT budget_cost_events_idempotency_unique UNIQUE (tenant_id, cost_idempotency_key),
    CONSTRAINT budget_cost_events_amount_check CHECK (amount_usd >= 0),
    CONSTRAINT budget_cost_events_currency_check CHECK (currency = 'USD')
);

CREATE INDEX idx_budget_cost_events_tenant_period
    ON budget_cost_events (tenant_id, occurred_at DESC);

CREATE INDEX idx_budget_cost_events_request
    ON budget_cost_events (tenant_id, request_id)
    WHERE request_id IS NOT NULL;

CREATE OR REPLACE FUNCTION create_default_budget_policy()
RETURNS TRIGGER AS $$
BEGIN
    INSERT INTO budget_policies (tenant_id, monthly_limit_usd)
    VALUES (
        NEW.id,
        CASE
            WHEN COALESCE(NEW.config->>'monthly_budget_usd', '') ~ '^\d+(\.\d{1,6})?$'
                THEN (NEW.config->>'monthly_budget_usd')::NUMERIC(18,6)
            ELSE 100.000000
        END
    )
    ON CONFLICT (tenant_id) DO NOTHING;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER trg_tenants_default_budget_policy
AFTER INSERT ON tenants
FOR EACH ROW EXECUTE FUNCTION create_default_budget_policy();

INSERT INTO budget_policies (tenant_id, monthly_limit_usd)
SELECT
    id,
    CASE
        WHEN COALESCE(config->>'monthly_budget_usd', '') ~ '^\d+(\.\d{1,6})?$'
            THEN (config->>'monthly_budget_usd')::NUMERIC(18,6)
        ELSE 100.000000
    END
FROM tenants
ON CONFLICT (tenant_id) DO NOTHING;

CREATE TRIGGER trg_budget_decisions_no_update
BEFORE UPDATE ON budget_decisions
FOR EACH ROW EXECUTE FUNCTION prevent_billing_usage_mutation();

CREATE TRIGGER trg_budget_decisions_no_delete
BEFORE DELETE ON budget_decisions
FOR EACH ROW EXECUTE FUNCTION prevent_billing_usage_mutation();

CREATE TRIGGER trg_budget_cost_events_no_update
BEFORE UPDATE ON budget_cost_events
FOR EACH ROW EXECUTE FUNCTION prevent_billing_usage_mutation();

CREATE TRIGGER trg_budget_cost_events_no_delete
BEFORE DELETE ON budget_cost_events
FOR EACH ROW EXECUTE FUNCTION prevent_billing_usage_mutation();

ALTER TABLE budget_policies ENABLE ROW LEVEL SECURITY;
ALTER TABLE budget_decisions ENABLE ROW LEVEL SECURITY;
ALTER TABLE budget_reservations ENABLE ROW LEVEL SECURITY;
ALTER TABLE budget_cost_events ENABLE ROW LEVEL SECURITY;

CREATE POLICY budget_policies_tenant_isolation ON budget_policies
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

CREATE POLICY budget_decisions_tenant_isolation ON budget_decisions
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

CREATE POLICY budget_reservations_tenant_isolation ON budget_reservations
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

CREATE POLICY budget_cost_events_tenant_isolation ON budget_cost_events
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);
