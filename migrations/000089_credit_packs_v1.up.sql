-- Additive: old orders and ledger entries keep their original, unlimited credit.
ALTER TABLE service_plans ADD COLUMN credit_validity_seconds BIGINT DEFAULT NULL
    CHECK (credit_validity_seconds IS NULL OR credit_validity_seconds > 0);
ALTER TABLE payment_orders ADD COLUMN credit_validity_seconds BIGINT DEFAULT NULL;
ALTER TABLE platform_admin_credit_commands ADD COLUMN expires_at TIMESTAMPTZ DEFAULT NULL;
ALTER TABLE platform_admin_credit_commands ADD COLUMN grant_available_at TIMESTAMPTZ DEFAULT NULL;
ALTER TABLE platform_admin_credit_commands ADD COLUMN validity_seconds BIGINT DEFAULT NULL
 CHECK (validity_seconds IS NULL OR validity_seconds > 0);
CREATE FUNCTION credit_command_expiry_immutable_v1() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF NEW.validity_seconds IS DISTINCT FROM OLD.validity_seconds THEN
  RAISE EXCEPTION 'credit command validity is immutable';
 END IF;
 IF (NEW.expires_at IS DISTINCT FROM OLD.expires_at OR NEW.grant_available_at IS DISTINCT FROM OLD.grant_available_at)
 AND NOT (OLD.status='draft' AND NEW.status='dispatching' AND OLD.grant_available_at IS NULL
  AND NEW.grant_available_at=CURRENT_TIMESTAMP
  AND NEW.expires_at IS NOT DISTINCT FROM CASE WHEN OLD.validity_seconds IS NULL THEN OLD.expires_at
   ELSE CURRENT_TIMESTAMP + make_interval(secs=>OLD.validity_seconds::double precision) END) THEN
  RAISE EXCEPTION 'credit command expiry is immutable';
 END IF;
 RETURN NEW;
END; $$;
CREATE TRIGGER credit_command_expiry_immutable BEFORE UPDATE ON platform_admin_credit_commands
FOR EACH ROW EXECUTE FUNCTION credit_command_expiry_immutable_v1();

UPDATE service_plans SET is_active = FALSE, checkout_enabled = FALSE
WHERE product_kind = 'topup';
INSERT INTO service_plans
    (code, name, description, amount_vnd, original_amount_vnd, billing_period_months,
     billing_period_unit, billing_period_count, features, is_active, checkout_enabled,
     sort_order, product_kind, live_credit_minutes, credit_validity_seconds, cta_label)
VALUES
    ('day-30m', 'Gói 1 ngày · 30 phút', '30 phút trong 24 giờ kể từ thanh toán thành công.', 49000, 49000, 0, 'day', 1, '[]', TRUE, TRUE, 210, 'topup', 30, 86400, 'Mua gói'),
    ('day-60m', 'Gói 1 ngày · 60 phút', '60 phút trong 24 giờ kể từ thanh toán thành công.', 79000, 79000, 0, 'day', 1, '[]', TRUE, TRUE, 220, 'topup', 60, 86400, 'Mua gói'),
    ('week-420m', 'Gói 1 tuần · 420 phút', '7 giờ trong 7 × 24 giờ kể từ thanh toán thành công.', 499000, 499000, 0, 'day', 7, '[]', TRUE, TRUE, 230, 'topup', 420, 604800, 'Mua gói'),
    ('month-1800m', 'Gói 1 tháng · 1.800 phút', '30 giờ trong 30 × 24 giờ kể từ thanh toán thành công.', 1799000, 1799000, 0, 'day', 30, '[]', TRUE, TRUE, 240, 'topup', 1800, 2592000, 'Mua gói');

-- A lazily captured legacy net balance avoids rewriting any ledger or expiring old purchases.
CREATE TABLE live_credit_lot_accounts (
    tenant_id UUID PRIMARY KEY REFERENCES tenants(id),
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE TABLE live_credit_lots (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id),
    grant_key TEXT NOT NULL,
    granted_ms BIGINT NOT NULL,
    remaining_ms BIGINT NOT NULL,
    available_at TIMESTAMPTZ NOT NULL,
    expires_at TIMESTAMPTZ,
    UNIQUE (tenant_id, grant_key)
);
CREATE INDEX live_credit_lots_fefo ON live_credit_lots(tenant_id, expires_at, available_at);
-- Mutable allocation projection only; the financial ledger remains append-only.
CREATE TABLE live_credit_lot_sessions (
    tenant_id UUID NOT NULL REFERENCES tenants(id),
    business_session_id TEXT NOT NULL,
    runtime_session_id TEXT NOT NULL,
    generation TEXT NOT NULL,
    legacy_billed_ms BIGINT NOT NULL DEFAULT 0,
    PRIMARY KEY (tenant_id, business_session_id, runtime_session_id, generation)
);
CREATE TABLE live_credit_lot_allocations (
    tenant_id UUID NOT NULL REFERENCES tenants(id),
    business_session_id TEXT NOT NULL,
    runtime_session_id TEXT NOT NULL,
    generation TEXT NOT NULL,
    lot_id UUID NOT NULL REFERENCES live_credit_lots(id),
    amount_ms BIGINT NOT NULL,
    PRIMARY KEY (tenant_id, business_session_id, runtime_session_id, generation, lot_id)
);
ALTER TABLE live_credit_lot_accounts ENABLE ROW LEVEL SECURITY;
ALTER TABLE live_credit_lot_accounts FORCE ROW LEVEL SECURITY;
ALTER TABLE live_credit_lots ENABLE ROW LEVEL SECURITY;
ALTER TABLE live_credit_lots FORCE ROW LEVEL SECURITY;
ALTER TABLE live_credit_lot_sessions ENABLE ROW LEVEL SECURITY;
ALTER TABLE live_credit_lot_sessions FORCE ROW LEVEL SECURITY;
ALTER TABLE live_credit_lot_allocations ENABLE ROW LEVEL SECURITY;
ALTER TABLE live_credit_lot_allocations FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON live_credit_lot_accounts USING (tenant_id = current_setting('app.current_tenant', true)::uuid);
CREATE POLICY tenant_isolation ON live_credit_lots USING (tenant_id = current_setting('app.current_tenant', true)::uuid);
CREATE POLICY tenant_isolation ON live_credit_lot_sessions USING (tenant_id = current_setting('app.current_tenant', true)::uuid);
CREATE POLICY tenant_isolation ON live_credit_lot_allocations USING (tenant_id = current_setting('app.current_tenant', true)::uuid);
