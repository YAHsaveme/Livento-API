-- Rollback keeps every money fact and every audit route (golang-migrate marks the version dirty before this runs, so it must
-- never refuse): only the read-only audit rows view is removed. The refund table, the extended CHECKs and the revenue view
-- columns are additive and harmless to an older binary.
SET LOCAL lock_timeout = '5s';
DROP VIEW IF EXISTS public.platform_admin_audit_rows_v1;
