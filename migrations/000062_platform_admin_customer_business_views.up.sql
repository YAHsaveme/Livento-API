-- Admin V2 A2: read-only customer and business projections. Roles come from 51.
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
    EXECUTE format('GRANT SELECT (id, full_name, email, is_active, created_at) ON public.users TO %I', owner_role);
    EXECUTE format('GRANT SELECT (user_id, phone_e164, phone_verified_at, survey_email_consent, survey_phone_consent, consent_updated_at) ON public.customer_contact_profiles TO %I', owner_role);
    EXECUTE format('GRANT SELECT (user_id, tenant_id, role, joined_at) ON public.tenant_members TO %I', owner_role);
    -- tenants(id,created_at) were granted by 52 and must survive A2 rollback.
    EXECUTE format('GRANT SELECT (name) ON public.tenants TO %I', owner_role);
    EXECUTE format('GRANT SELECT (tenant_id, plan_id, status, current_period_start, current_period_end) ON public.customer_subscriptions TO %I', owner_role);
    EXECUTE format('GRANT SELECT (id, code, name) ON public.service_plans TO %I', owner_role);
    EXECUTE format('GRANT SELECT (id, user_id, tenant_id, plan_id, status, amount_vnd, currency, created_at, paid_at) ON public.payment_orders TO %I', owner_role);
    EXECUTE format('GRANT SELECT (route, outcome, event_count, recorded_at) ON public.platform_admin_audit TO %I', owner_role);
    -- Cross-workspace reads belong only to the non-login view owner.
    EXECUTE format('CREATE POLICY platform_admin_customer_business_select ON public.tenant_members FOR SELECT TO %I USING (true)', owner_role);
    EXECUTE format('CREATE POLICY platform_admin_customer_business_select ON public.customer_subscriptions FOR SELECT TO %I USING (true)', owner_role);
    EXECUTE format('CREATE POLICY platform_admin_customer_business_select ON public.payment_orders FOR SELECT TO %I USING (true)', owner_role);

    CREATE VIEW public.platform_admin_customers_v1 (user_id, full_name, email, is_active, signup_at, phone_e164, phone_verified_at, survey_email_consent, survey_phone_consent, consent_updated_at, current_subscriptions, last_paid_at) WITH (security_barrier = true) AS
    SELECT u.id, u.full_name, u.email, u.is_active, u.created_at,
        c.phone_e164, c.phone_verified_at,
        coalesce(c.survey_email_consent, 'unknown'), coalesce(c.survey_phone_consent, 'unknown'), c.consent_updated_at,
        coalesce((SELECT jsonb_agg(jsonb_build_object(
            'tenant_id', m.tenant_id, 'role', m.role, 'plan_id', s.plan_id, 'plan_code', p.code, 'plan_name', p.name,
            'status', s.status, 'current_period_start', s.current_period_start, 'current_period_end', s.current_period_end)
            ORDER BY m.tenant_id, s.current_period_start DESC NULLS LAST, s.plan_id)
            FROM public.tenant_members m JOIN public.customer_subscriptions s ON s.tenant_id=m.tenant_id
            JOIN public.service_plans p ON p.id=s.plan_id WHERE m.user_id=u.id), '[]'::jsonb),
        (SELECT max(p.paid_at) FROM public.payment_orders p
            WHERE p.user_id=u.id AND p.status='paid' AND p.paid_at IS NOT NULL AND isfinite(p.paid_at) AND p.paid_at >= p.created_at AND p.amount_vnd >= 1000 AND p.currency='VND')
    FROM public.users u LEFT JOIN public.customer_contact_profiles c ON c.user_id=u.id;

    CREATE VIEW public.platform_admin_customer_memberships_v1 (user_id, tenant_id, workspace_name, role, joined_at) WITH (security_barrier = true) AS
    SELECT m.user_id, m.tenant_id, t.name, m.role, m.joined_at
    FROM public.tenant_members m JOIN public.tenants t ON t.id=m.tenant_id;

    -- Safe payment facts include all states for transaction counts. An order's
    -- amount is revenue ONLY when paid with a valid timestamp (see aggregates).
    CREATE VIEW public.platform_admin_revenue_v1 (order_id, user_id, merchant_id, plan_id, plan_code, status, amount_vnd, currency, created_at, paid_at) WITH (security_barrier = true) AS
    SELECT o.id, o.user_id, o.tenant_id, o.plan_id, s.code, o.status, o.amount_vnd, o.currency, o.created_at, o.paid_at
    FROM public.payment_orders o JOIN public.service_plans s ON s.id=o.plan_id;
    COMMENT ON VIEW public.platform_admin_revenue_v1 IS
        'Transaction/order facts in all statuses, not a paid-revenue aggregate. Revenue requires paid status, non-null finite paid_at >= created_at, amount >= 1000 and VND currency; use the paid revenue aggregate views. Aggregate day buckets are UTC.';

    CREATE VIEW public.platform_admin_revenue_by_plan_v1 (bucket_at, plan_id, plan_code, plan_name, paid_order_count, revenue_vnd) WITH (security_barrier = true) AS
    SELECT date_trunc('day', p.paid_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC', p.plan_id, s.code, s.name,
        count(*)::bigint, sum(p.amount_vnd)
    FROM public.payment_orders p JOIN public.service_plans s ON s.id=p.plan_id
    WHERE p.status='paid' AND p.paid_at IS NOT NULL AND isfinite(p.paid_at) AND p.paid_at >= p.created_at AND p.amount_vnd >= 1000 AND p.currency='VND'
    GROUP BY date_trunc('day', p.paid_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC', p.plan_id, s.code, s.name;

    CREATE VIEW public.platform_admin_revenue_by_merchant_v1 (bucket_at, merchant_id, paid_order_count, revenue_vnd) WITH (security_barrier = true) AS
    SELECT date_trunc('day', p.paid_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC', p.tenant_id,
        count(*)::bigint, sum(p.amount_vnd)
    FROM public.payment_orders p
    WHERE p.status='paid' AND p.paid_at IS NOT NULL AND isfinite(p.paid_at) AND p.paid_at >= p.created_at AND p.amount_vnd >= 1000 AND p.currency='VND'
    GROUP BY date_trunc('day', p.paid_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC', p.tenant_id;

    -- Stable growth contract: at most 366 UTC day buckets + 120 UTC month
    -- buckets, including the current partial bucket. No future registrations.
    -- Consumers choose ONE bucket_kind and a bounded [from,to) window;
    -- summing day and month together would double-count. Missing buckets are
    -- measured zero; these authoritative sources exist even without history.
    CREATE VIEW public.platform_admin_growth_v1 (bucket_kind, bucket_at, new_users, new_workspaces) WITH (security_barrier = true) AS
    WITH bounds AS (
        SELECT date_trunc('day', CURRENT_TIMESTAMP AT TIME ZONE 'UTC') AS day_at,
            date_trunc('month', CURRENT_TIMESTAMP AT TIME ZONE 'UTC') AS month_at
    ), buckets AS (
        SELECT 'day'::text AS kind, generate_series(day_at - interval '365 days', day_at, interval '1 day') AS at FROM bounds
        UNION ALL
        SELECT 'month', generate_series(month_at - interval '119 months', month_at, interval '1 month') FROM bounds
    ), facts AS (
        SELECT created_at, 1::bigint AS users, 0::bigint AS workspaces FROM public.users
        WHERE created_at >= ((SELECT month_at FROM bounds) - interval '119 months') AT TIME ZONE 'UTC'
            AND created_at <= CURRENT_TIMESTAMP
        UNION ALL
        SELECT created_at, 0::bigint, 1::bigint FROM public.tenants
        WHERE created_at >= ((SELECT month_at FROM bounds) - interval '119 months') AT TIME ZONE 'UTC'
            AND created_at <= CURRENT_TIMESTAMP
    ), counts AS (
        SELECT 'day'::text AS kind, date_trunc('day', created_at AT TIME ZONE 'UTC') AS at,
            sum(users) AS users, sum(workspaces) AS workspaces FROM facts
        WHERE created_at >= ((SELECT day_at FROM bounds) - interval '365 days') AT TIME ZONE 'UTC'
        GROUP BY date_trunc('day', created_at AT TIME ZONE 'UTC')
        UNION ALL
        SELECT 'month', date_trunc('month', created_at AT TIME ZONE 'UTC'), sum(users), sum(workspaces) FROM facts
        GROUP BY date_trunc('month', created_at AT TIME ZONE 'UTC')
    )
    SELECT b.kind, b.at AT TIME ZONE 'UTC', coalesce(c.users, 0)::bigint, coalesce(c.workspaces, 0)::bigint
    FROM buckets b LEFT JOIN counts c ON c.kind=b.kind AND c.at=b.at;

    CREATE VIEW public.platform_admin_audit_summary_v1 (route, outcome, event_count, recorded_at) WITH (security_barrier = true) AS
    SELECT route, outcome, event_count, recorded_at FROM public.platform_admin_audit;

    EXECUTE format('GRANT CREATE ON SCHEMA public TO %I', owner_role);
    FOREACH view_name IN ARRAY ARRAY['platform_admin_customers_v1','platform_admin_customer_memberships_v1','platform_admin_revenue_v1','platform_admin_revenue_by_plan_v1','platform_admin_revenue_by_merchant_v1','platform_admin_growth_v1','platform_admin_audit_summary_v1'] LOOP
        EXECUTE format('ALTER VIEW public.%I OWNER TO %I', view_name, owner_role);
        EXECUTE format('SET ROLE %I', owner_role);
        EXECUTE format('REVOKE ALL ON public.%I FROM PUBLIC', view_name);
        -- Clear creator default/custom ACLs, including any excessive reader
        -- privileges, while preserving the owner. Regrant only reader SELECT.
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
        EXECUTE format('SET ROLE %I', migrator);
    END LOOP;
    EXECUTE format('REVOKE CREATE ON SCHEMA public FROM %I', owner_role);
    EXECUTE format('REVOKE %I FROM %I', owner_role, migrator);
END $mig$;
