-- Run only after ALL old usage/customer/platform-admin processes have stopped
-- and their replacements understand expiry. This is a coordinated cutover.
BEGIN;
LOCK TABLE service_plans IN SHARE ROW EXCLUSIVE MODE;
DO $$
BEGIN
 IF (SELECT count(*) FROM service_plans
     WHERE (code, live_credit_minutes, credit_validity_seconds) IN
       (('day-30m',30,86400),('day-60m',60,86400),
        ('week-420m',420,604800),('month-1800m',1800,2592000))
       AND product_kind='topup') <> 4 THEN
   RAISE EXCEPTION 'credit packs v1 missing or invalid; abort activation';
 END IF;
END $$;
UPDATE service_plans SET is_active=TRUE, checkout_enabled=TRUE
WHERE code IN ('day-30m','day-60m','week-420m','month-1800m');
UPDATE service_plans SET is_active=FALSE, checkout_enabled=FALSE
WHERE product_kind='topup'
  AND code NOT IN ('day-30m','day-60m','week-420m','month-1800m');
COMMIT;
