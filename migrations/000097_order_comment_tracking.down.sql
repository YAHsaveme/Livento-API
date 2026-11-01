SET LOCAL lock_timeout = '5s';
-- golang-migrate marks a version dirty before it runs down SQL, so this never refuses: when any closed-intent result
-- exists the five tables are kept (rerun 000097 up to be consistent; it is re-runnable). Otherwise they are dropped.
-- Production rollback is NOT this file: turn LIVENTO_ORDER_TRACKING_ENABLED off and keep the tables
-- (docs/runbooks/order-comment-tracking.md).
DO $mig$
DECLARE
    has_data boolean := false;
BEGIN
    IF to_regclass('public.order_intent_results') IS NOT NULL THEN
        LOCK TABLE public.session_order_settings, public.order_intent_results IN ACCESS EXCLUSIVE MODE;
        EXECUTE 'SELECT EXISTS (SELECT 1 FROM public.order_intent_results)' INTO has_data;
    END IF;
    IF has_data THEN
        RAISE NOTICE 'order tracking rollback preserved existing results and its tables';
        RETURN;
    END IF;
    DROP FUNCTION IF EXISTS public.order_tracking_sweep_v1(timestamptz);
    DROP TABLE IF EXISTS public.order_intent_stats;
    DROP TABLE IF EXISTS public.order_intent_claims;
    DROP TABLE IF EXISTS public.order_intent_results;
    DROP TABLE IF EXISTS public.session_order_codes;
    DROP TABLE IF EXISTS public.session_order_settings;
END $mig$;
