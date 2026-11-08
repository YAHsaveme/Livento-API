-- Opens sale of the 10 plan-catalog-v2 packs (migration 000101 seeds them with checkout OFF; trial never opens).
-- Run only after migrations 000100/000101 are applied AND the new customer-service and usage-service are the only
-- ones running (an old customer-service would freeze no credit_granted and lose the credit), and after verifying
-- that usage-service can write the credit wallet (grants: docs/runbooks/live-credit-ledger.md). Safe to repeat.
-- Close the sale again: UPDATE service_plans SET checkout_enabled = FALSE WHERE code IN (the ten codes below);
BEGIN;
LOCK TABLE service_plans IN SHARE ROW EXCLUSIVE MODE;
DO $$
BEGIN
 IF (SELECT count(*) FROM service_plans
     WHERE code IN ('img10','img20','img50','vid1','vid3','vid5','live30','live55','combo-shop','combo-pro')
       AND product_kind = 'plan' AND is_active AND credit_granted > 0 AND credit_validity_seconds = 2592000) <> 10 THEN
   RAISE EXCEPTION 'plan catalog v2 missing or invalid; abort activation';
 END IF;
END $$;
UPDATE service_plans SET checkout_enabled = TRUE, updated_at = CURRENT_TIMESTAMP
WHERE code IN ('img10','img20','img50','vid1','vid3','vid5','live30','live55','combo-shop','combo-pro');
UPDATE service_plans SET checkout_enabled = FALSE WHERE code = 'trial';
COMMIT;
