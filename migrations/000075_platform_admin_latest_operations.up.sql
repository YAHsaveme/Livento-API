-- Latest operations: payment settlement/provider facts and aggregate-only
-- communications health. Roles come from 51; source column grants and SELECT
-- policies are the only additions. Only the non-login view owner reads sources.
SET LOCAL lock_timeout = '5s';
DO $mig$
DECLARE
    suffix text := left(encode(sha256(convert_to(current_database(), 'UTF8')), 'hex'), 16);
    owner_role text := 'platform_admin_view_' || suffix;
    reader_role text := 'platform_admin_read_' || suffix;
    migrator text := current_user;
    view_name text;
    acl_role text;
BEGIN
    IF (SELECT count(*) FROM pg_roles WHERE rolname IN (owner_role, reader_role)
        AND NOT (rolcanlogin OR rolsuper OR rolbypassrls OR rolcreaterole OR rolcreatedb OR rolreplication)) <> 2 THEN
        RAISE EXCEPTION 'missing or unsafe platform admin roles';
    END IF;
    EXECUTE format('GRANT %I TO %I WITH SET TRUE', owner_role, migrator);
    -- Safe payment facts only: no provider reference, checkout URL, grant key or reason.
    EXECUTE format('GRANT SELECT (provider,credit_grant_status,settled_at,paid_after_expiry,last_reconciled_at,product_kind) ON public.payment_orders TO %I', owner_role);
    -- Queue health needs only the closed status enum and the creation time.
    EXECUTE format('GRANT SELECT(status,created_at) ON public.email_outbox TO %I', owner_role);
    -- Cross-tenant queue reads belong only to the view owner. The tenant
    -- isolation policy for tenant-scoped roles is untouched.
    EXECUTE format('CREATE POLICY platform_admin_email_outbox_select ON public.email_outbox FOR SELECT TO %I USING (true)', owner_role);

    EXECUTE format('GRANT CREATE ON SCHEMA public TO %I', owner_role);
    EXECUTE format('SET ROLE %I', owner_role);
    -- Existing columns keep their order; new facts are appended. Owner and
    -- reader ACLs of the existing view survive the replacement.
    CREATE OR REPLACE VIEW public.platform_admin_revenue_v1 (order_id, user_id, merchant_id, plan_id, plan_code, status, amount_vnd, currency, created_at, paid_at, provider, credit_grant_status, settled_at, paid_after_expiry, last_reconciled_at, product_kind) WITH (security_barrier = true) AS
    SELECT o.id, o.user_id, o.tenant_id, o.plan_id, s.code, o.status, o.amount_vnd, o.currency, o.created_at, o.paid_at,
        o.provider, o.credit_grant_status, o.settled_at, o.paid_after_expiry, o.last_reconciled_at,
        -- Frozen on the order at checkout: a plan or a credit top-up, whatever the catalog says later.
        o.product_kind
    FROM public.payment_orders o JOIN public.service_plans s ON s.id=o.plan_id;
    COMMENT ON VIEW public.platform_admin_revenue_v1 IS
        'Transaction/order facts in all statuses, not a paid-revenue aggregate. Revenue requires paid status, non-null finite paid_at >= created_at, amount >= 1000 and VND currency; use the paid revenue aggregate views. Provider and settlement columns are safe operational facts.';

    -- Status and creation time only: safe to aggregate, never a recipient or content.
    CREATE VIEW public.platform_admin_email_outbox_v1 (status, created_at) WITH (security_barrier = true) AS
    SELECT e.status, e.created_at FROM public.email_outbox e;
    COMMENT ON VIEW public.platform_admin_email_outbox_v1 IS
        'Communications queue health: closed status enum and creation time only, for aggregate counts.';

    FOREACH view_name IN ARRAY ARRAY['platform_admin_revenue_v1','platform_admin_email_outbox_v1'] LOOP
        EXECUTE format('REVOKE ALL ON public.%I FROM PUBLIC', view_name);
        -- Clear creator default/custom ACLs, then regrant only reader SELECT.
        FOR acl_role IN
            SELECT DISTINCT r.rolname
            FROM pg_class c CROSS JOIN LATERAL aclexplode(c.relacl) acl
            JOIN pg_roles r ON r.oid = acl.grantee
            WHERE c.oid = to_regclass('public.' || view_name)
                AND acl.grantee <> owner_role::regrole
        LOOP
            EXECUTE format('REVOKE ALL ON public.%I FROM %I', view_name, acl_role);
        END LOOP;
        EXECUTE format('GRANT SELECT ON public.%I TO %I', view_name, reader_role);
    END LOOP;
    EXECUTE format('SET ROLE %I', migrator);
    EXECUTE format('REVOKE CREATE ON SCHEMA public FROM %I', owner_role);
    EXECUTE format('REVOKE %I FROM %I', owner_role, migrator);
END $mig$;

-- Canonical audit route for GET /operations/communications.
ALTER TABLE public.platform_admin_audit
    DROP CONSTRAINT platform_admin_audit_check,
    ADD CONSTRAINT platform_admin_audit_check
        CHECK ((window_from IS NULL AND window_to IS NULL AND page_limit IS NULL AND page_offset IS NULL)
            OR (window_from IS NOT NULL AND window_to IS NOT NULL AND page_limit IS NOT NULL AND page_offset IS NOT NULL
                AND window_to > window_from
                AND window_to - window_from <= CASE
                    WHEN route IN ('overview', 'users', 'revenue', 'merchants', 'audit-security',
                                   'analytics-web', 'analytics-studio', 'analytics-geography', 'data-quality',
                                   'feedback-summary', 'feedback-list', 'survey-contacts', 'operations-communications') THEN interval '366 days'
                    ELSE interval '31 days'
                END
                AND page_limit BETWEEN 1 AND 100 AND page_offset BETWEEN 0 AND 10000)),
    DROP CONSTRAINT platform_admin_audit_route_check,
    ADD CONSTRAINT platform_admin_audit_route_check CHECK (route IN ('authoring-settings', 'credit-commands', 'credit-summary', 'dashboard','overview','users','revenue','merchants','audit-security','analytics-web','analytics-studio','analytics-realtime','analytics-geography','data-quality','feedback-summary','feedback-list','survey-contacts','me','logout','fx','contacts-reveal','customer-detail','customer-profile','customer-state','support-list','support-detail','support-history','support-summary','support-command','operations-communications','unknown'));
