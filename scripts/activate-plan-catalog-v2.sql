-- Opens sale of the 10 plan-catalog-v2 packs (migration 000101 seeds them with checkout OFF, 000110 gives them their three fixed
-- allowances: live minutes, photo units and video units; trial never opens).
-- Run only after migrations 000100..000110 are applied AND, in this order, every consumer is the new build:
-- usage-service (unit wallet), customer-service (freezes photo_units_granted / video_units_granted), and the avatar-eligibility
-- consumers ai-host-service, stream-service and ai-connector-service (they must read eligibility_rank). Verify the wallet
-- endpoints first (grants: docs/runbooks/live-credit-ledger.md). Safe to repeat.
-- The whole script is one transaction: every pack must match the price sheet EXACTLY (same numbers as migration 000110)
-- or nothing is enabled. Close the sale again: UPDATE service_plans SET checkout_enabled = FALSE WHERE code IN (the ten codes).
BEGIN;
LOCK TABLE service_plans IN SHARE ROW EXCLUSIVE MODE;
DO $$
DECLARE bad text;
BEGIN
 SELECT string_agg(e.code, ', ' ORDER BY e.code) INTO bad
 FROM (VALUES
    ('img10',      50000,   0, 10, 0, 30),
    ('img20',     100000,   0, 22, 0, 30),
    ('img50',     250000,   0, 55, 0, 30),
    ('vid1',       49000,   0,  0, 1, 30),
    ('vid3',      147000,   0,  5, 3, 30),
    ('vid5',      245000,   0,  0, 6, 30),
    ('live30',    249000,  30, 10, 0, 30),
    ('live55',    419000,  55, 10, 1, 30),
    ('combo-shop', 499000, 55, 20, 2, 30),
    ('combo-pro',  999000, 110, 45, 4, 30)
 ) AS e(code, amount_vnd, minutes, photo_units, video_units, days)
 LEFT JOIN service_plans p
   ON p.code = e.code AND p.is_active AND p.product_kind = 'plan'
  AND p.amount_vnd = e.amount_vnd AND p.original_amount_vnd = e.amount_vnd
  AND COALESCE(p.live_credit_minutes, 0) = e.minutes AND p.photo_units = e.photo_units AND p.video_units = e.video_units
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
