-- Orders then settle from the current plan row again (the pre-000095 behaviour).
SET LOCAL lock_timeout = '5s';

ALTER TABLE payment_orders
    DROP COLUMN IF EXISTS frozen_entitlements,
    DROP COLUMN IF EXISTS frozen_plan_snapshot,
    DROP COLUMN IF EXISTS frozen_period_count,
    DROP COLUMN IF EXISTS frozen_period_unit;
