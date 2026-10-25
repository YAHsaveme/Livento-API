-- Roll forward only: purchased minutes, allocation history and new packs are retained on purpose.
-- The up migration is idempotent (IF NOT EXISTS / ON CONFLICT DO NOTHING), so up -> down -> up is safe.
-- To stop selling the new packs, run:
--   UPDATE service_plans SET is_active=FALSE, checkout_enabled=FALSE WHERE code IN ('day-30m','day-60m','week-420m','month-1800m');
SELECT 1;
