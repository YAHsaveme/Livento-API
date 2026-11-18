SET LOCAL lock_timeout = '5s';
-- Dropping the column loses only the quoted comment words; names, ids, links, quantities and times stay in 000118's
-- table. The guard keeps the rollback from failing when 000118 was already rolled back (its table is gone).
DO $mig$
BEGIN
    IF to_regclass('public.order_intent_closers') IS NOT NULL THEN
        ALTER TABLE public.order_intent_closers DROP COLUMN IF EXISTS comment_text;
    END IF;
END $mig$;
