-- Rollback of the credit wallet. It refuses to run while any credit could still be owed or held:
--   * a wallet lot or ledger row exists (dropping would silently destroy balances), or
--   * a payment order with frozen credit_granted > 0 is still unresolved: unpaid but able to settle (status pending), or
--     paid with the grant not yet delivered (credit_grant_status pending/failed). Dropping the column would erase that
--     obligation. Resolved states: grant 'granted', or order failed/cancelled/expired.
-- It must run as a superuser or BYPASSRLS role: the wallet tables are FORCE ROW LEVEL SECURITY, and `row_security = off`
-- does NOT bypass FORCE for a plain (non-BYPASSRLS) table owner, so such a role could not see every row and is refused.
DO $guard$
DECLARE has_rows boolean;
BEGIN
    IF NOT (SELECT rolsuper OR rolbypassrls FROM pg_roles WHERE rolname = current_user) THEN
        RAISE EXCEPTION 'run the credit wallet rollback as a superuser or BYPASSRLS role (FORCE RLS would hide wallet rows from the guard)';
    END IF;
    IF to_regclass('public.credit_wallet_lots') IS NOT NULL THEN
        EXECUTE 'SELECT EXISTS (SELECT 1 FROM credit_wallet_lots) OR EXISTS (SELECT 1 FROM credit_wallet_ledger)' INTO has_rows;
        IF has_rows THEN
            RAISE EXCEPTION 'credit wallet has balances or ledger rows; refusing to drop them. Export and clear them deliberately first';
        END IF;
    END IF;
    IF EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = 'public' AND table_name = 'payment_orders' AND column_name = 'credit_granted') THEN
        EXECUTE 'SELECT EXISTS (SELECT 1 FROM payment_orders WHERE credit_granted > 0 AND credit_grant_status <> ''granted'' AND status IN (''pending'', ''paid''))' INTO has_rows;
        IF has_rows THEN
            RAISE EXCEPTION 'payment orders with credit_granted > 0 are still unpaid (pending) or paid but not yet granted; settle or resolve them before rolling back';
        END IF;
    END IF;
END $guard$;
DROP TABLE IF EXISTS credit_wallet_allocations;
DROP TABLE IF EXISTS credit_wallet_ledger;
DROP TABLE IF EXISTS credit_wallet_lots;
DROP FUNCTION IF EXISTS credit_wallet_ledger_append_only();
ALTER TABLE payment_orders DROP CONSTRAINT IF EXISTS payment_orders_credit_grant_frozen_check;
ALTER TABLE payment_orders ADD CONSTRAINT payment_orders_credit_grant_frozen_check
    CHECK (credit_grant_ms = 0 OR (grant_key IS NOT NULL AND grant_reason IS NOT NULL));
ALTER TABLE payment_orders DROP CONSTRAINT IF EXISTS payment_orders_credit_granted_check;
ALTER TABLE payment_orders DROP COLUMN IF EXISTS credit_granted;
ALTER TABLE service_plans DROP CONSTRAINT IF EXISTS service_plans_credit_granted_check;
ALTER TABLE service_plans DROP COLUMN IF EXISTS eligibility_rank;
ALTER TABLE service_plans DROP COLUMN IF EXISTS credit_granted;
