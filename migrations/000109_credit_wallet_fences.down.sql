SET LOCAL lock_timeout = '5s';
-- Rollback of the credit wallet fences. Like the 000100 rollback it must run as a superuser or BYPASSRLS role: the table is
-- FORCE ROW LEVEL SECURITY, so any other role could not see every fence and might drop a table that still holds some. It locks
-- the table first, then REFUSES while any fence exists: a fence keeps a closed attempt from charging late, and dropping it
-- would reopen that hole. An unused install drops cleanly.
DO $mig$
DECLARE has_rows boolean;
BEGIN
    IF NOT (SELECT rolsuper OR rolbypassrls FROM pg_roles WHERE rolname = current_user) THEN
        RAISE EXCEPTION 'run the credit wallet fence rollback as a superuser or BYPASSRLS role (FORCE RLS would hide fences from the guard)';
    END IF;
    IF to_regclass('public.credit_wallet_fences') IS NOT NULL THEN
        LOCK TABLE public.credit_wallet_fences IN ACCESS EXCLUSIVE MODE;
        EXECUTE 'SELECT EXISTS (SELECT 1 FROM public.credit_wallet_fences)' INTO has_rows;
        IF has_rows THEN
            RAISE EXCEPTION 'credit wallet fences exist; refusing to drop them (a late consume of a closed key would charge again). Clear them deliberately first';
        END IF;
        DROP TABLE public.credit_wallet_fences;
    END IF;
END $mig$;
