DO $guard$
BEGIN
    IF to_regclass('public.customer_contact_profiles') IS NOT NULL AND EXISTS (SELECT 1 FROM public.customer_contact_profiles) THEN
        RAISE EXCEPTION 'refusing to roll back: public.customer_contact_profiles holds customer data; export it first (irreversible)';
    END IF;
END $guard$;
DROP TABLE IF EXISTS customer_contact_profiles;
