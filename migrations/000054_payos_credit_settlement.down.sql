-- Development rollback only. Do NOT run this in an environment that has PayOS orders, settled
-- orders or credit grants: it discards the settlement and grant records. In production roll the
-- application back (the schema is additive and backward compatible) and repair forward.
DROP TRIGGER IF EXISTS payment_order_events_no_truncate ON payment_order_events;
DROP TRIGGER IF EXISTS payment_order_events_no_edit ON payment_order_events;
DROP TABLE IF EXISTS payment_order_events;
DROP FUNCTION IF EXISTS payment_order_events_append_only();
DROP INDEX IF EXISTS uq_payment_orders_grant_key;
DROP INDEX IF EXISTS idx_payment_orders_credit_grant_due;
DROP INDEX IF EXISTS idx_payment_orders_unsettled;
DROP SEQUENCE IF EXISTS payos_order_code_seq;
ALTER TABLE payment_orders
    DROP CONSTRAINT IF EXISTS payment_orders_credit_grant_frozen_check,
    DROP CONSTRAINT IF EXISTS payment_orders_credit_grant_status_check,
    DROP CONSTRAINT IF EXISTS payment_orders_credit_grant_ms_check,
    DROP COLUMN IF EXISTS last_reconciled_at,
    DROP COLUMN IF EXISTS provider_payment_link_id,
    DROP COLUMN IF EXISTS paid_after_expiry,
    DROP COLUMN IF EXISTS settled_at,
    DROP COLUMN IF EXISTS credit_granted_at,
    DROP COLUMN IF EXISTS credit_grant_next_at,
    DROP COLUMN IF EXISTS credit_grant_attempts,
    DROP COLUMN IF EXISTS credit_grant_status,
    DROP COLUMN IF EXISTS grant_reason,
    DROP COLUMN IF EXISTS grant_key,
    DROP COLUMN IF EXISTS plan_catalog_version,
    DROP COLUMN IF EXISTS credit_grant_ms;
ALTER TABLE service_plans
    DROP CONSTRAINT IF EXISTS service_plans_live_credit_minutes_check,
    DROP COLUMN IF EXISTS live_credit_minutes;
ALTER TABLE payment_orders DROP CONSTRAINT IF EXISTS payment_orders_provider_check;
ALTER TABLE payment_orders
    ADD CONSTRAINT payment_orders_provider_check CHECK (provider IN ('momo'));
