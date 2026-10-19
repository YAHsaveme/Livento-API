SET LOCAL lock_timeout = '5s';
-- Audit evidence is append-only: refuse (changing nothing) while any
-- communications read was recorded, since the route check could not be restored.
DO $mig$
DECLARE
    suffix text := left(encode(sha256(convert_to(current_database(), 'UTF8')), 'hex'), 16);
    owner_role text := 'platform_admin_view_' || suffix;
    reader_role text := 'platform_admin_read_' || suffix;
    migrator text := current_user;
BEGIN
    IF EXISTS (SELECT 1 FROM public.platform_admin_audit WHERE route = 'operations-communications') THEN
        RAISE EXCEPTION 'platform admin communications audit evidence exists; downgrade refused';
    END IF;
    EXECUTE format('GRANT %I TO %I WITH SET TRUE', owner_role, migrator);
    EXECUTE format('GRANT CREATE ON SCHEMA public TO %I', owner_role);
    EXECUTE format('SET ROLE %I', owner_role);
    DROP VIEW IF EXISTS public.platform_admin_email_outbox_v1, public.platform_admin_revenue_v1;
    -- Restore the exact 000062 revenue projection and its reader-only ACL.
    CREATE VIEW public.platform_admin_revenue_v1 (order_id, user_id, merchant_id, plan_id, plan_code, status, amount_vnd, currency, created_at, paid_at) WITH (security_barrier = true) AS
    SELECT o.id, o.user_id, o.tenant_id, o.plan_id, s.code, o.status, o.amount_vnd, o.currency, o.created_at, o.paid_at
    FROM public.payment_orders o JOIN public.service_plans s ON s.id=o.plan_id;
    COMMENT ON VIEW public.platform_admin_revenue_v1 IS
        'Transaction/order facts in all statuses, not a paid-revenue aggregate. Revenue requires paid status, non-null finite paid_at >= created_at, amount >= 1000 and VND currency; use the paid revenue aggregate views. Aggregate day buckets are UTC.';
    REVOKE ALL ON public.platform_admin_revenue_v1 FROM PUBLIC;
    EXECUTE format('GRANT SELECT ON public.platform_admin_revenue_v1 TO %I', reader_role);
    EXECUTE format('SET ROLE %I', migrator);
    DROP POLICY IF EXISTS platform_admin_email_outbox_select ON public.email_outbox;
    EXECUTE format('REVOKE SELECT(status,created_at) ON public.email_outbox FROM %I', owner_role);
    EXECUTE format('REVOKE SELECT (provider,credit_grant_status,settled_at,paid_after_expiry,last_reconciled_at,product_kind) ON public.payment_orders FROM %I', owner_role);
    EXECUTE format('REVOKE CREATE ON SCHEMA public FROM %I', owner_role);
    EXECUTE format('REVOKE %I FROM %I', owner_role, migrator);
END $mig$;
ALTER TABLE public.platform_admin_audit
    DROP CONSTRAINT platform_admin_audit_check,
    ADD CONSTRAINT platform_admin_audit_check
        CHECK ((window_from IS NULL AND window_to IS NULL AND page_limit IS NULL AND page_offset IS NULL)
            OR (window_from IS NOT NULL AND window_to IS NOT NULL AND page_limit IS NOT NULL AND page_offset IS NOT NULL
                AND window_to > window_from
                AND window_to - window_from <= CASE
                    WHEN route IN ('overview', 'users', 'revenue', 'merchants', 'audit-security',
                                   'analytics-web', 'analytics-studio', 'analytics-geography', 'data-quality',
                                   'feedback-summary', 'feedback-list', 'survey-contacts') THEN interval '366 days'
                    ELSE interval '31 days'
                END
                AND page_limit BETWEEN 1 AND 100 AND page_offset BETWEEN 0 AND 10000)),
    DROP CONSTRAINT platform_admin_audit_route_check,
    ADD CONSTRAINT platform_admin_audit_route_check CHECK (route IN ('authoring-settings', 'credit-commands', 'credit-summary', 'dashboard','overview','users','revenue','merchants','audit-security','analytics-web','analytics-studio','analytics-realtime','analytics-geography','data-quality','feedback-summary','feedback-list','survey-contacts','me','logout','fx','contacts-reveal','customer-detail','customer-profile','customer-state','support-list','support-detail','support-history','support-summary','support-command','unknown'));
