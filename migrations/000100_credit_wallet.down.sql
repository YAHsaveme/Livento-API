-- Development rollback only: drops the credit wallet. Never run after real purchases (it deletes balances).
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
ALTER TABLE service_plans DROP COLUMN IF EXISTS credit_granted;
