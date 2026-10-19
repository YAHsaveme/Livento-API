DO $guard$
BEGIN
    IF to_regclass('public.customer_feedback') IS NOT NULL AND EXISTS (SELECT 1 FROM public.customer_feedback) THEN
        RAISE EXCEPTION 'refusing to roll back: public.customer_feedback holds customer data; export it first (irreversible)';
    END IF;
END $guard$;
DROP TABLE IF EXISTS customer_feedback;