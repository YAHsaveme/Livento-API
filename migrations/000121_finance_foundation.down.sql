-- Rollback keeps every money fact: movements, claims, review items, evidence, receipts, classifications, counters and
-- their append-only guards stay (golang-migrate marks the version dirty before this runs, so it must never refuse).
-- Removed: the masked read views and the commit-time guard on payment_orders, which pins payment_orders.settled_at and
-- would block older rollbacks that drop that column. The widened provider and order-event CHECKs stay: narrowing them
-- could refuse rows that already exist. Re-running the up migration restores everything idempotently.
SET LOCAL lock_timeout = '5s';
DROP VIEW IF EXISTS public.platform_admin_finance_movements_v1;
DROP VIEW IF EXISTS public.platform_admin_finance_claims_v1;
DROP VIEW IF EXISTS public.platform_admin_finance_review_items_v1;
DROP VIEW IF EXISTS public.platform_admin_finance_receipts_v1;
DROP VIEW IF EXISTS public.platform_admin_finance_tenant_classes_v1;
DROP TRIGGER IF EXISTS payment_orders_settlement_movement ON payment_orders;
DROP FUNCTION IF EXISTS finance_settlement_requires_movement();
