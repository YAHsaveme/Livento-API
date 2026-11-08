-- Opens sale of the 10 plan-catalog-v2 packs (migration 000101 seeds them with checkout OFF; trial never opens).
-- Run only after migrations 000100/000101 are applied AND, in this order, every consumer is the new build:
-- usage-service (credit wallet), customer-service (freezes credit_granted), and the avatar-eligibility consumers
-- ai-host-service, stream-service and ai-connector-service (they must read eligibility_rank). Verify the wallet
-- endpoints first (grants: docs/runbooks/live-credit-ledger.md). Safe to repeat.
-- The whole script is one transaction: every pack must match the price sheet EXACTLY (same numbers as migration 000101)
-- or nothing is enabled. Close the sale again: UPDATE service_plans SET checkout_enabled = FALSE WHERE code IN (the ten codes).
BEGIN;
LOCK TABLE service_plans IN SHARE ROW EXCLUSIVE MODE;
DO $$
DECLARE bad text;
BEGIN
 SELECT string_agg(e.code, ', ' ORDER BY e.code) INTO bad
 FROM (VALUES
    ('img10',      50000, 0,  50, 30),
    ('img20',     100000, 0, 110, 30),
    ('img50',     250000, 0, 275, 30),
    ('vid1',       49000, 0,  49, 30),
    ('vid3',      147000, 0, 172, 30),
    ('vid5',      245000, 0, 294, 30),
    ('live30',    249000, 30, 50, 30),
    ('live55',    419000, 55, 100, 30),
    ('combo-shop', 499000, 55, 198, 30),
    ('combo-pro',  999000, 110, 421, 30)
 ) AS e(code, amount_vnd, minutes, credit, days)
 LEFT JOIN service_plans p
   ON p.code = e.code AND p.is_active AND p.product_kind = 'plan'
  AND p.amount_vnd = e.amount_vnd AND p.original_amount_vnd = e.amount_vnd
  AND COALESCE(p.live_credit_minutes, 0) = e.minutes AND p.credit_granted = e.credit
  AND p.credit_validity_seconds = e.days * 86400
  AND p.billing_period_unit = 'day' AND p.billing_period_count = e.days AND p.billing_period_months = 0
 WHERE p.id IS NULL;
 IF bad IS NOT NULL THEN
   RAISE EXCEPTION 'plan catalog v2 missing or drifted from the price sheet (%); abort activation', bad;
 END IF;
END $$;
UPDATE service_plans SET checkout_enabled = TRUE, updated_at = CURRENT_TIMESTAMP
WHERE code IN ('img10','img20','img50','vid1','vid3','vid5','live30','live55','combo-shop','combo-pro');
UPDATE service_plans SET checkout_enabled = FALSE WHERE code = 'trial';
COMMIT;
