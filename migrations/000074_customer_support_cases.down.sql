SET LOCAL lock_timeout = '5s';
-- Old versions can read the retained bounded audit route names. Rollback never
-- deletes immutable mutation audit rows just to restore an old route allowlist.
DROP VIEW IF EXISTS public.platform_admin_support_events_v1;
DROP VIEW IF EXISTS public.platform_admin_support_cases_v1;
DROP TABLE IF EXISTS public.customer_support_command_receipts;
DROP TABLE IF EXISTS public.customer_support_case_events;
DROP TABLE IF EXISTS public.customer_support_cases;
DROP FUNCTION IF EXISTS public.customer_support_case_guard();
