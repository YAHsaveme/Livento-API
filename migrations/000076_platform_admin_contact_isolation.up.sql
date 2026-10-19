-- Contact isolation. The restricted reader role never sees a raw email or phone: it reads masked
-- forms from the customer, feedback and survey views (an operator still finds a customer by part of an
-- email through a boolean predicate function),
-- and the only door to a raw value is a SECURITY DEFINER function that the audit login alone may
-- call, and only while a fresh 'authorized' disclosure evidence row for that exact customer and
-- channel exists. The audit login is the service's own trusted write path: it can append evidence,
-- so this makes every raw read leave a row and keeps the reader out; it does not make the audit login
-- an independent authority.
SET LOCAL lock_timeout = '5s';
DO $mig$
DECLARE
    suffix text := left(encode(sha256(convert_to(current_database(), 'UTF8')), 'hex'), 16);
    owner_role text := 'platform_admin_view_' || suffix;
    reader_role text := 'platform_admin_read_' || suffix;
    audit_role text := 'platform_admin_audit_' || suffix;
    migrator text := current_user;
    fn text;
    acl_role text;
BEGIN
    IF (SELECT count(*) FROM pg_roles WHERE rolname IN (owner_role, reader_role, audit_role)
        AND NOT (rolcanlogin OR rolsuper OR rolbypassrls OR rolcreaterole OR rolcreatedb OR rolreplication)) <> 3 THEN
        RAISE EXCEPTION 'missing or unsafe platform admin roles';
    END IF;
    EXECUTE format('GRANT %I TO %I WITH SET TRUE', owner_role, migrator);
    -- The reveal function runs as the view owner and checks the evidence it needs, nothing else.
    EXECUTE format('GRANT SELECT (disclosure_id, customer_id, contact_field, outcome, recorded_at) ON public.platform_admin_contact_disclosure_audit TO %I', owner_role);
    EXECUTE format('GRANT CREATE ON SCHEMA public TO %I', owner_role);
    EXECUTE format('SET ROLE %I', owner_role);

    -- Same white space as Go's strings.TrimSpace, so the SQL masks and the email hash agree with the Go ones.
    CREATE OR REPLACE FUNCTION public.platform_admin_trim(raw text) RETURNS text
    LANGUAGE sql IMMUTABLE PARALLEL SAFE SET search_path = pg_catalog, public AS $f$
        SELECT btrim(raw, E' \t\n\r\f\v\u0085                 　')
    $f$;

    -- Same forms as maskEmail / maskPhone in contact_disclosure.go (a Go test pins the parity).
    CREATE OR REPLACE FUNCTION public.platform_admin_mask_email(raw text) RETURNS text
    LANGUAGE sql IMMUTABLE PARALLEL SAFE SET search_path = pg_catalog, public AS $f$
        SELECT CASE
            WHEN raw IS NULL OR t.s = '' THEN NULL
            WHEN t.at > 1 AND t.at < char_length(t.s) THEN
                (CASE WHEN t.at - 1 < 2 THEN '***' ELSE left(t.s, 1) || '***' END)
                || '@' ||
                (CASE WHEN char_length(t.labels[1]) < 2 THEN '***' ELSE left(t.labels[1], 1) || '***' END)
                || (CASE WHEN cardinality(t.labels) > 1 AND t.labels[cardinality(t.labels)] <> ''
                         THEN '.' || t.labels[cardinality(t.labels)] ELSE '' END)
            ELSE '***' END
        FROM (
            SELECT s, at, string_to_array(substr(s, at + 1), '.') AS labels
            FROM (SELECT public.platform_admin_trim(raw) AS s) b
            CROSS JOIN LATERAL (SELECT char_length(b.s) - strpos(reverse(b.s), '@') + 1 AS at) p
        ) t
    $f$;
    CREATE OR REPLACE FUNCTION public.platform_admin_mask_phone(raw text) RETURNS text
    LANGUAGE sql IMMUTABLE PARALLEL SAFE SET search_path = pg_catalog, public AS $f$
        SELECT CASE
            WHEN raw IS NULL OR d.digits = '' THEN NULL
            WHEN char_length(d.digits) >= 8 AND d.digits ~ '^[0-9]+$' THEN '+' || left(d.digits, 2) || '***' || right(d.digits, 2)
            ELSE '***' END
        FROM (SELECT CASE WHEN public.platform_admin_trim(raw) LIKE '+%' THEN substr(public.platform_admin_trim(raw), 2) ELSE public.platform_admin_trim(raw) END AS digits) d
    $f$;

    -- Existing columns keep their order; the privacy-safe forms are appended.
    CREATE OR REPLACE VIEW public.platform_admin_customers_v1 (user_id, full_name, email, is_active, signup_at, phone_e164, phone_verified_at, survey_email_consent, survey_phone_consent, consent_updated_at, current_subscriptions, last_paid_at,
        email_masked, phone_masked, has_email, has_phone) WITH (security_barrier = true) AS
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
            WHERE p.user_id=u.id AND p.status='paid' AND p.paid_at IS NOT NULL AND isfinite(p.paid_at) AND p.paid_at >= p.created_at AND p.amount_vnd >= 1000 AND p.currency='VND'),
        public.platform_admin_mask_email(u.email), public.platform_admin_mask_phone(c.phone_e164),
        public.platform_admin_trim(u.email) <> '', c.phone_e164 IS NOT NULL
    FROM public.users u LEFT JOIN public.customer_contact_profiles c ON c.user_id=u.id;

    -- The feedback and survey views read the customer view as their owner, so they carry the same
    -- raw columns; the reader gets their masked forms instead.
    CREATE OR REPLACE VIEW public.platform_admin_feedback_v1
        (feedback_id, submitted_at, category, rating, message, allow_follow_up, status, source,
         user_id, full_name, email, phone_e164, workspace_id, workspace_name, plan_summary,
         email_masked, phone_masked)
        WITH (security_barrier = true) AS
    SELECT f.id, f.created_at, f.category, f.rating, f.message, f.allow_follow_up, f.status, f.source,
        c.user_id, c.full_name, c.email, c.phone_e164,
        f.tenant_id, m.workspace_name,
        coalesce((
            SELECT jsonb_agg(s.value)
            FROM jsonb_array_elements(c.current_subscriptions) AS s(value)
            WHERE s.value->>'tenant_id' = f.tenant_id::text
        ), '[]'::jsonb),
        c.email_masked, c.phone_masked
    FROM public.customer_feedback f
    JOIN public.platform_admin_customers_v1 c ON c.user_id = f.user_id
    LEFT JOIN public.platform_admin_customer_memberships_v1 m
        ON m.user_id = f.user_id AND m.tenant_id = f.tenant_id;

    CREATE OR REPLACE VIEW public.platform_admin_survey_eligible_v1
        (user_id, full_name, email, phone_e164, signup_at, consent_updated_at,
         current_subscriptions, last_paid_at, channel, email_masked, phone_masked)
        WITH (security_barrier = true) AS
    SELECT c.user_id, c.full_name,
        (CASE WHEN ch.channel = 'email' THEN c.email ELSE NULL END)::varchar(255),
        (CASE WHEN ch.channel = 'phone' THEN c.phone_e164 ELSE NULL END)::text,
        c.signup_at, c.consent_updated_at, c.current_subscriptions, c.last_paid_at, ch.channel,
        (CASE WHEN ch.channel = 'email' THEN c.email_masked ELSE NULL END)::text,
        (CASE WHEN ch.channel = 'phone' THEN c.phone_masked ELSE NULL END)::text
    FROM public.platform_admin_customers_v1 c
    CROSS JOIN LATERAL (VALUES ('email'::text), ('phone'::text)) AS ch(channel)
    WHERE c.is_active AND (
        (ch.channel = 'email' AND c.survey_email_consent = 'opted_in' AND nullif(public.platform_admin_trim(c.email), '') IS NOT NULL)
        OR
        (ch.channel = 'phone' AND c.survey_phone_consent = 'opted_in' AND c.phone_e164 IS NOT NULL AND c.phone_verified_at IS NOT NULL)
    );

    -- Finding a customer by part of an email: a boolean per user, never the address. At least three
    -- characters, so a single letter cannot be used to walk the address list.
    CREATE OR REPLACE FUNCTION public.platform_admin_email_contains(p_user uuid, p_part text) RETURNS boolean
    LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public AS $f$
        SELECT p_part IS NOT NULL AND char_length(p_part) >= 3
            AND EXISTS (SELECT 1 FROM public.users u
                        WHERE u.id = p_user AND strpos(lower(public.platform_admin_trim(u.email)), lower(p_part)) > 0)
    $f$;

    CREATE OR REPLACE FUNCTION public.platform_admin_reveal_contact(p_disclosure uuid, p_customer uuid, p_field text) RETURNS text
    LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = pg_catalog, public AS $f$
    DECLARE v text;
    BEGIN
        IF p_field NOT IN ('email', 'phone') THEN
            RAISE EXCEPTION 'unsupported contact field' USING ERRCODE = '22023';
        END IF;
        IF NOT EXISTS (SELECT 1 FROM public.platform_admin_contact_disclosure_audit a
            WHERE a.disclosure_id = p_disclosure AND a.customer_id = p_customer AND a.contact_field = p_field
              AND a.outcome = 'authorized'
              AND a.recorded_at <= clock_timestamp() AND a.recorded_at > clock_timestamp() - interval '2 minutes') THEN
            RAISE EXCEPTION 'contact reveal needs fresh authorized disclosure evidence' USING ERRCODE = '42501';
        END IF;
        SELECT CASE p_field WHEN 'email' THEN nullif(public.platform_admin_trim(c.email), '') ELSE c.phone_e164 END INTO v
        FROM public.platform_admin_customers_v1 c WHERE c.user_id = p_customer;
        RETURN v;
    END
    $f$;
    REVOKE ALL ON FUNCTION public.platform_admin_trim(text), public.platform_admin_mask_email(text), public.platform_admin_mask_phone(text), public.platform_admin_reveal_contact(uuid, uuid, text), public.platform_admin_email_contains(uuid, text) FROM PUBLIC;
    -- Creator default privileges or earlier grants must not leave any other role with EXECUTE either.
    FOR fn IN SELECT unnest(ARRAY['public.platform_admin_trim(text)', 'public.platform_admin_mask_email(text)',
                                  'public.platform_admin_mask_phone(text)', 'public.platform_admin_reveal_contact(uuid,uuid,text)',
                                  'public.platform_admin_email_contains(uuid,text)']) LOOP
        FOR acl_role IN
            SELECT DISTINCT r.rolname
            FROM pg_proc p CROSS JOIN LATERAL aclexplode(p.proacl) acl
            JOIN pg_roles r ON r.oid = acl.grantee
            WHERE p.oid = to_regprocedure(fn) AND acl.grantee <> owner_role::regrole
        LOOP
            EXECUTE format('REVOKE ALL ON FUNCTION %s FROM %I', fn, acl_role);
        END LOOP;
    END LOOP;
    EXECUTE format('GRANT EXECUTE ON FUNCTION public.platform_admin_reveal_contact(uuid, uuid, text) TO %I', audit_role);
    -- Function privileges are checked against the caller, not the view owner: the reader runs the pure helpers.
    EXECUTE format('GRANT EXECUTE ON FUNCTION public.platform_admin_trim(text), public.platform_admin_mask_email(text), public.platform_admin_mask_phone(text) TO %I', reader_role);

    EXECUTE format('GRANT EXECUTE ON FUNCTION public.platform_admin_email_contains(uuid, text) TO %I', reader_role);

    -- The reader keeps every column except the raw channels: revoke the whole-view grant, then list the
    -- allowed columns.
    EXECUTE format('REVOKE SELECT ON public.platform_admin_customers_v1, public.platform_admin_feedback_v1, public.platform_admin_survey_eligible_v1 FROM %I', reader_role);
    EXECUTE format('GRANT SELECT (user_id, full_name, is_active, signup_at, phone_verified_at, survey_email_consent, survey_phone_consent, consent_updated_at, current_subscriptions, last_paid_at, email_masked, phone_masked, has_email, has_phone) ON public.platform_admin_customers_v1 TO %I', reader_role);
    EXECUTE format('GRANT SELECT (feedback_id, submitted_at, category, rating, message, allow_follow_up, status, source, user_id, full_name, workspace_id, workspace_name, plan_summary, email_masked, phone_masked) ON public.platform_admin_feedback_v1 TO %I', reader_role);
    EXECUTE format('GRANT SELECT (user_id, full_name, signup_at, consent_updated_at, current_subscriptions, last_paid_at, channel, email_masked, phone_masked) ON public.platform_admin_survey_eligible_v1 TO %I', reader_role);
    EXECUTE format('SET ROLE %I', migrator);
    EXECUTE format('REVOKE CREATE ON SCHEMA public FROM %I', owner_role);
    EXECUTE format('REVOKE %I FROM %I', owner_role, migrator);
END $mig$;
