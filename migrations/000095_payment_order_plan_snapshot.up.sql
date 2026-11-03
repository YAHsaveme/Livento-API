-- Freeze what a plan purchase delivers on the order at checkout, next to the credit frozen by 000054:
-- the billing period and the plan/entitlement snapshots the settlement copies onto customer_subscriptions.
-- Settlement reads these columns; a catalog edit between checkout and the payment callback no longer
-- changes what the customer receives. Orders created before this migration keep NULL here and settle
-- from the current plan row, as before. Additive and nullable: no rewrite, an older binary ignores them.
-- Named frozen_* so they never collide with customer_subscriptions.plan_snapshot/entitlements_snapshot.
SET LOCAL lock_timeout = '5s';

ALTER TABLE payment_orders
    ADD COLUMN IF NOT EXISTS frozen_period_unit VARCHAR(16),
    ADD COLUMN IF NOT EXISTS frozen_period_count SMALLINT,
    ADD COLUMN IF NOT EXISTS frozen_plan_snapshot JSONB,
    ADD COLUMN IF NOT EXISTS frozen_entitlements JSONB;
