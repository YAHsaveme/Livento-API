SET LOCAL lock_timeout = '5s';
-- golang-migrate marks a version dirty before it runs down SQL, so this never refuses: when any row exists the table
-- is kept (rerun 000117 up to be consistent; it is re-runnable). The rows hold the script pointers and generation
-- budgets of live sessions, which are not recoverable elsewhere. Otherwise the table is dropped.
DO $mig$
BEGIN
    IF to_regclass('public.session_script_preparation') IS NOT NULL THEN
        LOCK TABLE public.session_script_preparation IN ACCESS EXCLUSIVE MODE;
        IF EXISTS (SELECT 1 FROM public.session_script_preparation) THEN
            RAISE NOTICE 'script preparation rollback preserved existing rows and its table';
            RETURN;
        END IF;
    END IF;
    DROP TABLE IF EXISTS public.session_script_preparation;
END $mig$;
