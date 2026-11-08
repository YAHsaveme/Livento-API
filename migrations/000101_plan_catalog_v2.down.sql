-- Rollback: closes sale of every new pack, restores the legacy plans exactly as the up migration found them, and
-- deletes only the new rows nothing references (an order or subscription keeps its plan row, inactive).
UPDATE service_plans SET checkout_enabled = FALSE
WHERE code IN ('img10', 'img20', 'img50', 'vid1', 'vid3', 'vid5', 'live30', 'live55', 'combo-shop', 'combo-pro', 'trial');
DELETE FROM service_plans
WHERE code IN ('img10', 'img20', 'img50', 'vid1', 'vid3', 'vid5', 'live30', 'live55', 'combo-shop', 'combo-pro', 'trial')
  AND NOT EXISTS (SELECT 1 FROM payment_orders o WHERE o.plan_id = service_plans.id)
  AND NOT EXISTS (SELECT 1 FROM customer_subscriptions s WHERE s.plan_id = service_plans.id);
UPDATE service_plans SET is_active = FALSE
WHERE code IN ('img10', 'img20', 'img50', 'vid1', 'vid3', 'vid5', 'live30', 'live55', 'combo-shop', 'combo-pro', 'trial');
UPDATE service_plans sp SET is_active = b.was_active, checkout_enabled = b.was_checkout_enabled, updated_at = CURRENT_TIMESTAMP
FROM plan_catalog_v2_backup b WHERE b.code = sp.code;
DROP TABLE IF EXISTS plan_catalog_v2_backup;
