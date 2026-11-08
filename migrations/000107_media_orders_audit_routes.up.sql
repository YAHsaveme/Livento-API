-- Access log of the team media-order routes. Adds 'media-orders' (read) and 'media-order-commands' (write) to whatever the
-- route CHECK currently allows (the list is read back from the live constraint), so it composes with the other migrations
-- that also extend that list. Additive.
SET LOCAL lock_timeout = '5s';
DO $mig$
DECLARE routes text[]; def text;
BEGIN
    SELECT pg_get_constraintdef(oid) INTO def FROM pg_constraint
     WHERE conrelid = 'public.platform_admin_audit'::regclass AND conname = 'platform_admin_audit_route_check';
    IF def IS NULL THEN RAISE EXCEPTION 'platform_admin_audit_route_check is missing'; END IF;
    SELECT array_agg(m[1]) INTO routes FROM regexp_matches(def, '''([^'']+)''', 'g') AS m;
    IF 'unknown' <> ALL (routes) THEN RAISE EXCEPTION 'platform_admin_audit_route_check has an unexpected shape'; END IF;
    IF 'media-orders' = ANY (routes) THEN RETURN; END IF;
    routes := array_cat(routes, ARRAY['media-orders', 'media-order-commands']);
    ALTER TABLE public.platform_admin_audit DROP CONSTRAINT platform_admin_audit_route_check;
    EXECUTE 'ALTER TABLE public.platform_admin_audit ADD CONSTRAINT platform_admin_audit_route_check CHECK (route IN ('
        || (SELECT string_agg(format('%L', r), ',') FROM unnest(routes) AS r) || '))';
END $mig$;
