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
    EXECUTE format('GRANT SELECT (id, user_id, tenant_id, category, rating, message, allow_follow_up, status, source, created_at) ON public.customer_feedback TO %I', owner_role);

    CREATE VIEW public.platform_admin_feedback_v1
        (feedback_id, submitted_at, category, rating, message, allow_follow_up, status, source,
         user_id, full_name, email, phone_e164, workspace_id, workspace_name, plan_summary)
        WITH (security_barrier = true) AS
    SELECT f.id, f.created_at, f.category, f.rating, f.message, f.allow_follow_up, f.status, f.source,
        c.user_id, c.full_name, c.email, c.phone_e164,
        f.tenant_id, m.workspace_name,
        coalesce((
            SELECT jsonb_agg(s.value)
            FROM jsonb_array_elements(c.current_subscriptions) AS s(value)
            WHERE s.value->>'tenant_id' = f.tenant_id::text
        ), '[]'::jsonb)
    FROM public.customer_feedback f
    JOIN public.platform_admin_customers_v1 c ON c.user_id = f.user_id
    LEFT JOIN public.platform_admin_customer_memberships_v1 m
        ON m.user_id = f.user_id AND m.tenant_id = f.tenant_id;

    CREATE VIEW public.platform_admin_survey_eligible_v1
        (user_id, full_name, email, phone_e164, signup_at, consent_updated_at,
         current_subscriptions, last_paid_at, channel)
        WITH (security_barrier = true) AS
    SELECT c.user_id, c.full_name, c.email, c.phone_e164, c.signup_at, c.consent_updated_at,
        c.current_subscriptions, c.last_paid_at, 'email'::text
    FROM public.platform_admin_customers_v1 c
    WHERE c.is_active
      AND c.survey_email_consent = 'opted_in'
      AND nullif(btrim(c.email), '') IS NOT NULL
    UNION ALL
    SELECT c.user_id, c.full_name, c.email, c.phone_e164, c.signup_at, c.consent_updated_at,
        c.current_subscriptions, c.last_paid_at, 'phone'::text
    FROM public.platform_admin_customers_v1 c
    WHERE c.is_active
      AND c.survey_phone_consent = 'opted_in'
      AND c.phone_e164 IS NOT NULL;

    EXECUTE format('GRANT CREATE ON SCHEMA public TO %I', owner_role);
    FOREACH view_name IN ARRAY ARRAY['platform_admin_feedback_v1','platform_admin_survey_eligible_v1'] LOOP
        EXECUTE format('ALTER VIEW public.%I OWNER TO %I', view_name, owner_role);
        EXECUTE format('SET ROLE %I', owner_role);
        EXECUTE format('REVOKE ALL ON public.%I FROM PUBLIC', view_name);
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
