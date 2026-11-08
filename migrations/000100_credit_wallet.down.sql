-- Rollback of the credit wallet. Refuses to run once any wallet row exists: dropping would silently destroy balances.
-- (row_security is off so the check also sees rows hidden by RLS; the migration role is the table owner/superuser.)
SET LOCAL row_security = off;
DO $guard$
DECLARE has_rows boolean;
BEGIN
    IF to_regclass('public.credit_wallet_lots') IS NOT NULL THEN
        EXECUTE 'SELECT EXISTS (SELECT 1 FROM credit_wallet_lots) OR EXISTS (SELECT 1 FROM credit_wallet_ledger)' INTO has_rows;
        IF has_rows THEN
            RAISE EXCEPTION 'credit wallet has balances or ledger rows; refusing to drop them. Export and clear them deliberately first';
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
