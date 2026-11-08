-- Rollback keeps every money fact (refund records, order events) and the extended CHECK (golang-migrate marks the version dirty before
-- this runs, so it must never refuse); only the read-only audit rows view is removed. The revenue view keeps its refund columns.
SET LOCAL lock_timeout = '5s';
DROP VIEW IF EXISTS public.platform_admin_audit_rows_v1;
