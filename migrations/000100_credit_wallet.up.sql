-- Group 1: a second, separate wallet. Live MINUTES stay in live_credit_lots (000089/000090); the
-- plan-granted CREDIT (1 credit = 1000 VND; photo 5, video 49) lives in the tables below. The two never
-- convert. Same shape as the minute wallet: append-only ledger + lots consumed oldest-expiry-first (FEFO).
-- Additive and idempotent: old binaries ignore every new column and table.
SET LOCAL lock_timeout = '5s';

ALTER TABLE service_plans ADD COLUMN IF NOT EXISTS credit_granted INTEGER NOT NULL DEFAULT 0;
ALTER TABLE service_plans DROP CONSTRAINT IF EXISTS service_plans_credit_granted_check;
ALTER TABLE service_plans ADD CONSTRAINT service_plans_credit_granted_check CHECK (credit_granted >= 0);

-- Avatar eligibility ("minimum plan") compares this rank, not sort_order, so a plan's place in the catalog display
-- order and its tier are independent. NULL means "use sort_order" (every legacy plan); 000101 sets it for the new packs.
ALTER TABLE service_plans ADD COLUMN IF NOT EXISTS eligibility_rank INTEGER;

-- Frozen on the order at checkout next to credit_grant_ms, so a catalog edit never changes a paid order.
ALTER TABLE payment_orders ADD COLUMN IF NOT EXISTS credit_granted INTEGER NOT NULL DEFAULT 0;
ALTER TABLE payment_orders DROP CONSTRAINT IF EXISTS payment_orders_credit_granted_check;
ALTER TABLE payment_orders ADD CONSTRAINT payment_orders_credit_granted_check CHECK (credit_granted >= 0);
-- Both grants share one key, one status and one retry worker, so a credit-only order needs the key too.
ALTER TABLE payment_orders DROP CONSTRAINT IF EXISTS payment_orders_credit_grant_frozen_check;
ALTER TABLE payment_orders ADD CONSTRAINT payment_orders_credit_grant_frozen_check
    CHECK ((credit_grant_ms = 0 AND credit_granted = 0) OR (grant_key IS NOT NULL AND grant_reason IS NOT NULL));

CREATE TABLE IF NOT EXISTS credit_wallet_lots (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id),
    grant_key TEXT NOT NULL,
    granted BIGINT NOT NULL CHECK (granted > 0),
    remaining BIGINT NOT NULL,
    available_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    expires_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE (tenant_id, grant_key),
    CONSTRAINT credit_wallet_lots_remaining_check CHECK (remaining >= 0 AND remaining <= granted)
);
CREATE INDEX IF NOT EXISTS credit_wallet_lots_fefo ON credit_wallet_lots (tenant_id, expires_at, available_at);

-- Append-only money trail. amount is always positive; entry_kind gives the direction.
CREATE TABLE IF NOT EXISTS credit_wallet_ledger (
    id BIGSERIAL PRIMARY KEY,
    tenant_id UUID NOT NULL REFERENCES tenants(id),
    entry_kind TEXT NOT NULL CHECK (entry_kind IN ('grant', 'consume', 'refund')),
    amount BIGINT NOT NULL CHECK (amount > 0),
    idempotency_key TEXT NOT NULL CHECK (char_length(idempotency_key) BETWEEN 1 AND 200),
    ref_key TEXT,
    actor_id TEXT NOT NULL CHECK (char_length(actor_id) BETWEEN 1 AND 100),
    reason TEXT NOT NULL CHECK (char_length(reason) BETWEEN 1 AND 200),
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE (tenant_id, idempotency_key)
);
CREATE OR REPLACE FUNCTION credit_wallet_ledger_append_only() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN RAISE EXCEPTION 'credit wallet ledger is append-only'; END; $$;
DROP TRIGGER IF EXISTS credit_wallet_ledger_no_edit ON credit_wallet_ledger;
CREATE TRIGGER credit_wallet_ledger_no_edit BEFORE UPDATE OR DELETE ON credit_wallet_ledger
    FOR EACH ROW EXECUTE FUNCTION credit_wallet_ledger_append_only();

-- Which lots a consumption took from, so a refund returns credit to the ORIGINAL lot (and its expiry).
CREATE TABLE IF NOT EXISTS credit_wallet_allocations (
    tenant_id UUID NOT NULL REFERENCES tenants(id),
    consume_key TEXT NOT NULL,
    lot_id UUID NOT NULL REFERENCES credit_wallet_lots(id),
    amount BIGINT NOT NULL CHECK (amount > 0),
    refunded BIGINT NOT NULL DEFAULT 0,
    PRIMARY KEY (tenant_id, consume_key, lot_id),
    CONSTRAINT credit_wallet_allocations_refund_check CHECK (refunded >= 0 AND refunded <= amount)
);

ALTER TABLE credit_wallet_lots ENABLE ROW LEVEL SECURITY;
ALTER TABLE credit_wallet_lots FORCE ROW LEVEL SECURITY;
ALTER TABLE credit_wallet_ledger ENABLE ROW LEVEL SECURITY;
ALTER TABLE credit_wallet_ledger FORCE ROW LEVEL SECURITY;
ALTER TABLE credit_wallet_allocations ENABLE ROW LEVEL SECURITY;
ALTER TABLE credit_wallet_allocations FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON credit_wallet_lots;
CREATE POLICY tenant_isolation ON credit_wallet_lots USING (tenant_id = current_setting('app.current_tenant', true)::uuid);
DROP POLICY IF EXISTS tenant_isolation ON credit_wallet_ledger;
CREATE POLICY tenant_isolation ON credit_wallet_ledger USING (tenant_id = current_setting('app.current_tenant', true)::uuid);
DROP POLICY IF EXISTS tenant_isolation ON credit_wallet_allocations;
CREATE POLICY tenant_isolation ON credit_wallet_allocations USING (tenant_id = current_setting('app.current_tenant', true)::uuid);

-- Privileges. Migrations do not know the usage-service login, so mirror the live-minute wallet: every role that can
-- UPDATE live_credit_lots (other than its owner) gets the same access to the credit wallet. Without such a role
-- (owner-shaped deployment) nothing is granted and docs/runbooks/live-credit-ledger.md lists the statements.
DO $grants$
DECLARE r text;
BEGIN
    FOR r IN
        SELECT DISTINCT a.grantee::regrole::text
        FROM pg_class c, LATERAL aclexplode(c.relacl) a
        WHERE c.oid = 'public.live_credit_lots'::regclass AND a.privilege_type = 'UPDATE'
          AND a.grantee <> 0 AND a.grantee <> c.relowner
    LOOP
        EXECUTE format('GRANT SELECT, INSERT, UPDATE ON credit_wallet_lots, credit_wallet_allocations TO %s', r);
        EXECUTE format('GRANT SELECT, INSERT ON credit_wallet_ledger TO %s', r);
        EXECUTE format('GRANT USAGE ON SEQUENCE credit_wallet_ledger_id_seq TO %s', r);
    END LOOP;
END $grants$;
