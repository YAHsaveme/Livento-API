-- Contact isolation. The restricted reader role never sees a raw email or phone: it reads masked
-- forms and an exact-match hash from the customer view, and the only door to a raw value is a
-- SECURITY DEFINER function that the audit login alone may call, and only while a fresh
-- 'authorized' disclosure evidence row for that exact customer and channel exists.
SET LOCAL lock_timeout = '5s';
DO $mig$
DECLARE
    suffix text := left(encode(sha256(convert_to(current_database(), 'UTF8')), 'hex'), 16);
    owner_role text := 'platform_admin_view_' || suffix;
    reader_role text := 'platform_admin_read_' || suffix;
    audit_role text := 'platform_admin_audit_' || suffix;
    migrator text := current_user;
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
            FROM (SELECT btrim(raw) AS s) b
            CROSS JOIN LATERAL (SELECT char_length(b.s) - strpos(reverse(b.s), '@') + 1 AS at) p
        ) t
    $f$;
    CREATE OR REPLACE FUNCTION public.platform_admin_mask_phone(raw text) RETURNS text
    LANGUAGE sql IMMUTABLE PARALLEL SAFE SET search_path = pg_catalog, public AS $f$
        SELECT CASE
            WHEN raw IS NULL OR d.digits = '' THEN NULL
            WHEN char_length(d.digits) >= 8 AND d.digits ~ '^[0-9]+$' THEN '+' || left(d.digits, 2) || '***' || right(d.digits, 2)
            ELSE '***' END
        FROM (SELECT CASE WHEN btrim(raw) LIKE '+%' THEN substr(btrim(raw), 2) ELSE btrim(raw) END AS digits) d
    $f$;

    -- Existing columns keep their order; the privacy-safe forms are appended.
    CREATE OR REPLACE VIEW public.platform_admin_customers_v1 (user_id, full_name, email, is_active, signup_at, phone_e164, phone_verified_at, survey_email_consent, survey_phone_consent, consent_updated_at, current_subscriptions, last_paid_at,
        email_masked, phone_masked, has_email, has_phone, email_hash) WITH (security_barrier = true) AS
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
        u.email <> '', c.phone_e164 IS NOT NULL,
        CASE WHEN btrim(u.email) = '' THEN NULL ELSE encode(sha256(convert_to(lower(btrim(u.email)), 'UTF8')), 'hex') END
    FROM public.users u LEFT JOIN public.customer_contact_profiles c ON c.user_id=u.id;

    CREATE OR REPLACE FUNCTION public.platform_admin_reveal_contact(p_disclosure uuid, p_customer uuid, p_field text) RETURNS text
    LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = pg_catalog, public AS $f$
    DECLARE v text;
    BEGIN
        IF p_field NOT IN ('email', 'phone') THEN
            RAISE EXCEPTION 'unsupported contact field' USING ERRCODE = '22023';
        END IF;
        IF NOT EXISTS (SELECT 1 FROM public.platform_admin_contact_disclosure_audit a
            WHERE a.disclosure_id = p_disclosure AND a.customer_id = p_customer AND a.contact_field = p_field
              AND a.outcome = 'authorized' AND a.recorded_at > clock_timestamp() - interval '2 minutes') THEN
            RAISE EXCEPTION 'contact reveal needs fresh authorized disclosure evidence' USING ERRCODE = '42501';
        END IF;
        SELECT CASE p_field WHEN 'email' THEN nullif(btrim(c.email), '') ELSE c.phone_e164 END INTO v
        FROM public.platform_admin_customers_v1 c WHERE c.user_id = p_customer;
        RETURN v;
    END
    $f$;
    REVOKE ALL ON FUNCTION public.platform_admin_mask_email(text), public.platform_admin_mask_phone(text), public.platform_admin_reveal_contact(uuid, uuid, text) FROM PUBLIC;
    EXECUTE format('GRANT EXECUTE ON FUNCTION public.platform_admin_reveal_contact(uuid, uuid, text) TO %I', audit_role);
    -- Function privileges are checked against the caller, not the view owner: the reader runs the two pure masks.
    EXECUTE format('GRANT EXECUTE ON FUNCTION public.platform_admin_mask_email(text), public.platform_admin_mask_phone(text) TO %I', reader_role);

    -- The reader keeps every column except the two raw channels: revoke the whole-view grant, then
    -- list the allowed columns.
    EXECUTE format('REVOKE SELECT ON public.platform_admin_customers_v1 FROM %I', reader_role);
    EXECUTE format('GRANT SELECT (user_id, full_name, is_active, signup_at, phone_verified_at, survey_email_consent, survey_phone_consent, consent_updated_at, current_subscriptions, last_paid_at, email_masked, phone_masked, has_email, has_phone, email_hash) ON public.platform_admin_customers_v1 TO %I', reader_role);
    EXECUTE format('SET ROLE %I', migrator);
    EXECUTE format('REVOKE CREATE ON SCHEMA public FROM %I', owner_role);
    EXECUTE format('REVOKE %I FROM %I', owner_role, migrator);
END $mig$;
