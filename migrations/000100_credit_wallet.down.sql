-- Rollback of the credit wallet tables. It refuses to run while any wallet lot or ledger row exists: dropping would
-- silently destroy balances. It must run as a superuser or BYPASSRLS role: the wallet tables are FORCE ROW LEVEL
-- SECURITY, and `row_security = off` does NOT bypass FORCE for a plain (non-BYPASSRLS) table owner, so such a role could
-- not see every row and is refused.
-- The columns service_plans.credit_granted, service_plans.eligibility_rank, payment_orders.credit_granted and the relaxed
-- payment_orders_credit_grant_frozen_check are deliberately KEPT: they are additive and harmless to old binaries, and
-- payment_orders.credit_granted is the frozen obligation of orders that can still settle late (expired or failed orders
-- are settled when a payment arrives), so dropping it could lose credit that is owed.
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
END $guard$;
DROP TABLE IF EXISTS credit_wallet_allocations;
DROP TABLE IF EXISTS credit_wallet_ledger;
DROP TABLE IF EXISTS credit_wallet_lots;
DROP FUNCTION IF EXISTS credit_wallet_ledger_append_only();
