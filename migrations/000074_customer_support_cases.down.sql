SET LOCAL lock_timeout = '5s';
DO $guard$
BEGIN
    IF to_regclass('public.customer_support_cases') IS NOT NULL AND (EXISTS (SELECT 1 FROM public.customer_support_cases) OR EXISTS (SELECT 1 FROM public.customer_support_case_events) OR EXISTS (SELECT 1 FROM public.customer_support_command_receipts)) THEN
        RAISE EXCEPTION 'refusing to roll back: public.customer_support_cases holds customer data; export it first (irreversible)';
    END IF;
END $guard$;
-- Old versions can read the retained bounded audit route names. Rollback never
-- deletes immutable mutation audit rows just to restore an old route allowlist.
DROP VIEW IF EXISTS public.platform_admin_support_events_v1;
DROP VIEW IF EXISTS public.platform_admin_support_cases_v1;
DROP TABLE IF EXISTS public.customer_support_command_receipts;
DROP TABLE IF EXISTS public.customer_support_case_events;
DROP TABLE IF EXISTS public.customer_support_cases;
DROP FUNCTION IF EXISTS public.customer_support_case_guard();
