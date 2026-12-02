-- OC3 finance read reports (ADR-007, task CX-2): access-log labels for the admin.finance.read routes.
-- Adds the nine labels to whatever the route CHECK currently allows (read back from the live constraint, like 000104/000107) and
-- lets the windowed finance routes span 366 days like revenue (the list routes without a window log no window). Additive: audit
-- rows and the append-only guards are untouched.
SET LOCAL lock_timeout = '5s';
DO $mig$
DECLARE
    def text;
    routes text[];
    labels text[] := ARRAY['finance-cash', 'finance-cash-export', 'finance-movements', 'finance-movements-export',
                           'finance-review-items', 'finance-claims', 'finance-receipts', 'finance-tenant-classes', 'finance-abandonment'];
    windowed text := '''finance-cash'', ''finance-cash-export'', ''finance-movements'', ''finance-movements-export'', '
                  || '''finance-receipts'', ''finance-abandonment''';
BEGIN
    SELECT pg_get_constraintdef(c.oid) INTO def FROM pg_constraint c
     WHERE c.conrelid = 'public.platform_admin_audit'::regclass AND c.conname = 'platform_admin_audit_route_check';
    IF def IS NULL THEN RAISE EXCEPTION 'platform_admin_audit_route_check is missing'; END IF;
    SELECT array_agg(DISTINCT m[1]) INTO routes FROM regexp_matches(def, '''([^'']+)''', 'g') AS m;
    IF 'unknown' <> ALL (routes) THEN RAISE EXCEPTION 'platform_admin_audit_route_check has an unexpected shape'; END IF;
    IF NOT (labels <@ routes) THEN
        routes := ARRAY(SELECT DISTINCT unnest(routes || labels));
        EXECUTE format('ALTER TABLE public.platform_admin_audit DROP CONSTRAINT platform_admin_audit_route_check, '
                    || 'ADD CONSTRAINT platform_admin_audit_route_check CHECK (route IN (%s))',
            (SELECT string_agg(quote_literal(r), ',' ORDER BY r) FROM unnest(routes) r));
    END IF;

    -- The window check has one 366-day list (overview, revenue, revenue-orders, revenue-plans, ...); the rest get 31 days.
    SELECT pg_get_constraintdef(c.oid) INTO def FROM pg_constraint c
     WHERE c.conrelid = 'public.platform_admin_audit'::regclass AND c.conname = 'platform_admin_audit_check';
    IF def IS NULL THEN RAISE EXCEPTION 'platform_admin_audit_check is missing'; END IF;
    IF def NOT LIKE '%finance-cash%' THEN
        def := regexp_replace(def, '(''revenue-plans''(::[a-z ]+)?)', '\1, ' || windowed);
        IF def NOT LIKE '%finance-cash%' THEN RAISE EXCEPTION 'audit window check has an unexpected shape'; END IF;
        EXECUTE format('ALTER TABLE public.platform_admin_audit DROP CONSTRAINT platform_admin_audit_check, '
                    || 'ADD CONSTRAINT platform_admin_audit_check %s', def);
    END IF;
END $mig$;
