SET LOCAL lock_timeout = '5s';
DO $mig$
DECLARE
    suffix text := left(encode(sha256(convert_to(current_database(), 'UTF8')), 'hex'), 16);
    owner_role text := 'platform_admin_view_' || suffix;
    migrator text := current_user;
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = owner_role AND NOT (rolcanlogin OR rolsuper OR rolbypassrls OR rolcreaterole OR rolcreatedb OR rolreplication)) THEN
        RAISE EXCEPTION 'missing or unsafe platform admin view owner role';
    END IF;
    EXECUTE format('GRANT %I TO %I WITH SET TRUE', owner_role, migrator);
    EXECUTE format('GRANT CREATE ON SCHEMA public TO %I', owner_role);
    EXECUTE format('SET ROLE %I', owner_role);
    CREATE OR REPLACE VIEW public.platform_admin_survey_eligible_v1
        (user_id, full_name, email, phone_e164, signup_at, consent_updated_at,
         current_subscriptions, last_paid_at, channel)
        WITH (security_barrier = true) AS
    SELECT c.user_id, c.full_name,
        (CASE WHEN ch.channel = 'email' THEN c.email ELSE NULL END)::varchar(255),
        (CASE WHEN ch.channel = 'phone' THEN c.phone_e164 ELSE NULL END)::text,
        c.signup_at, c.consent_updated_at, c.current_subscriptions, c.last_paid_at, ch.channel
    FROM public.platform_admin_customers_v1 c
    CROSS JOIN LATERAL (VALUES ('email'::text), ('phone'::text)) AS ch(channel)
    WHERE c.is_active AND (
        (ch.channel = 'email' AND c.survey_email_consent = 'opted_in' AND nullif(btrim(c.email), '') IS NOT NULL)
        OR
        (ch.channel = 'phone' AND c.survey_phone_consent = 'opted_in' AND c.phone_e164 IS NOT NULL AND c.phone_verified_at IS NOT NULL)
    );
    EXECUTE format('SET ROLE %I', migrator);
    EXECUTE format('REVOKE CREATE ON SCHEMA public FROM %I', owner_role);
    EXECUTE format('REVOKE %I FROM %I', owner_role, migrator);
END $mig$;
