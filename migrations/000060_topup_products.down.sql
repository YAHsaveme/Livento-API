-- Development rollback only. Do not run once top-up orders exist: payment_orders.plan_id references these rows
-- (ON DELETE RESTRICT), so the delete below fails by design and nothing is lost.
DELETE FROM service_plans WHERE product_kind = 'topup';
ALTER TABLE service_plans
    DROP CONSTRAINT IF EXISTS service_plans_topup_credit_check,
    DROP CONSTRAINT IF EXISTS service_plans_product_kind_check;
ALTER TABLE service_plans DROP COLUMN IF EXISTS product_kind;
