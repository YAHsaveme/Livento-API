SET LOCAL lock_timeout = '5s';
-- golang-migrate marks a version dirty before it runs down SQL, so this never refuses: when any row exists the table
-- is kept (rerun 000118 up to be consistent; it is re-runnable). The rows are the shop's record of who closed an order
-- and are not recoverable elsewhere. Otherwise the table is dropped.
DO $mig$
BEGIN
    IF to_regclass('public.order_intent_closers') IS NOT NULL THEN
        LOCK TABLE public.order_intent_closers IN ACCESS EXCLUSIVE MODE;
        IF EXISTS (SELECT 1 FROM public.order_intent_closers) THEN
            RAISE NOTICE 'order closer rollback preserved existing rows and its table';
            RETURN;
        END IF;
    END IF;
    DROP TABLE IF EXISTS public.order_intent_closers;
END $mig$;
