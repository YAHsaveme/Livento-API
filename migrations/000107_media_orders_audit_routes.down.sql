SET LOCAL lock_timeout = '5s';
-- Never refuses evidence (see 000093): with audit rows for the routes the extended CHECK stays.
DO $mig$
DECLARE routes text[]; def text;
BEGIN
    IF EXISTS (SELECT 1 FROM public.platform_admin_audit WHERE route IN ('media-orders', 'media-order-commands')) THEN
        RAISE NOTICE 'media order route rollback preserved audit evidence and the extended route CHECK';
        RETURN;
    END IF;
    SELECT pg_get_constraintdef(oid) INTO def FROM pg_constraint
     WHERE conrelid = 'public.platform_admin_audit'::regclass AND conname = 'platform_admin_audit_route_check';
    IF def IS NULL THEN RETURN; END IF;
    SELECT array_agg(m[1]) INTO routes FROM regexp_matches(def, '''([^'']+)''', 'g') AS m;
    IF NOT ('media-orders' = ANY (routes)) THEN RETURN; END IF;
    ALTER TABLE public.platform_admin_audit DROP CONSTRAINT platform_admin_audit_route_check;
    EXECUTE 'ALTER TABLE public.platform_admin_audit ADD CONSTRAINT platform_admin_audit_route_check CHECK (route IN ('
        || (SELECT string_agg(format('%L', r), ',') FROM unnest(routes) AS r
             WHERE r NOT IN ('media-orders', 'media-order-commands')) || '))';
END $mig$;
