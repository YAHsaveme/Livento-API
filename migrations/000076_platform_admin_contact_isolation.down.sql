SET LOCAL lock_timeout = '5s';
-- The appended columns of the customer and feedback views, and the helper functions, stay (a view cannot
-- drop columns while later views read it; migration 62's down removes the customer view and the helpers,
-- 66's down removes the feedback view). The survey view is rebuilt exactly as migration 69 defines it,
-- because 69's down replaces it with fewer columns. Only the access change is undone.
DO $mig$
DECLARE
    suffix text := left(encode(sha256(convert_to(current_database(), 'UTF8')), 'hex'), 16);
    owner_role text := 'platform_admin_view_' || suffix;
    reader_role text := 'platform_admin_read_' || suffix;
    migrator text := current_user;
BEGIN
    EXECUTE format('GRANT %I TO %I WITH SET TRUE', owner_role, migrator);
    EXECUTE format('GRANT CREATE ON SCHEMA public TO %I', owner_role);
    EXECUTE format('SET ROLE %I', owner_role);
    DROP FUNCTION IF EXISTS public.platform_admin_reveal_contact(uuid, uuid, text);
    DROP FUNCTION IF EXISTS public.platform_admin_email_contains(uuid, text);
    DROP VIEW IF EXISTS public.platform_admin_survey_eligible_v1;
    CREATE VIEW public.platform_admin_survey_eligible_v1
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
    REVOKE ALL ON public.platform_admin_survey_eligible_v1 FROM PUBLIC;
    EXECUTE format('GRANT SELECT ON public.platform_admin_customers_v1, public.platform_admin_feedback_v1, public.platform_admin_survey_eligible_v1 TO %I', reader_role);
    EXECUTE format('SET ROLE %I', migrator);
    EXECUTE format('REVOKE CREATE ON SCHEMA public FROM %I', owner_role);
    EXECUTE format('REVOKE SELECT (disclosure_id, customer_id, contact_field, outcome, recorded_at) ON public.platform_admin_contact_disclosure_audit FROM %I', owner_role);
    EXECUTE format('REVOKE %I FROM %I', owner_role, migrator);
END $mig$;
