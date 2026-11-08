-- Development rollback: removes the unused new rows and does NOT reactivate the old catalog (do that by hand if
-- ever needed: activate-credit-packs-v1.sql style). A new row that an order or subscription already references is kept.
DELETE FROM service_plans
WHERE code IN ('img10', 'img20', 'img50', 'vid1', 'vid3', 'vid5', 'live30', 'live55', 'combo-shop', 'combo-pro', 'trial')
  AND NOT EXISTS (SELECT 1 FROM payment_orders o WHERE o.plan_id = service_plans.id)
  AND NOT EXISTS (SELECT 1 FROM customer_subscriptions s WHERE s.plan_id = service_plans.id);
