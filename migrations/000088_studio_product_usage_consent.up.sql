-- Independent from website cookies, legal acceptance, feedback and surveys.
CREATE TABLE IF NOT EXISTS studio_product_usage_consents (
 user_id uuid PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
 status text NOT NULL CHECK(status IN ('granted','denied')),
 policy_version text NOT NULL CHECK(length(policy_version) BETWEEN 1 AND 64),
 updated_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
ALTER TABLE studio_product_usage_consents ENABLE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS studio_product_usage_self ON studio_product_usage_consents;
CREATE POLICY studio_product_usage_self ON studio_product_usage_consents
 USING(user_id=NULLIF(current_setting('app.current_user_id',true),'')::uuid)
 WITH CHECK(user_id=NULLIF(current_setting('app.current_user_id',true),'')::uuid);
REVOKE ALL ON studio_product_usage_consents FROM PUBLIC;
-- Fixed aggregate only: no identities/PII or caller-controlled SQL. The migration
-- owner bypasses RLS like the existing platform-admin aggregate producers.
CREATE OR REPLACE FUNCTION studio_product_usage_consent_coverage()
RETURNS TABLE(granted_users bigint,total_users bigint)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path=pg_catalog AS $$
 SELECT (SELECT count(*) FROM public.studio_product_usage_consents c
 JOIN public.users u ON u.id=c.user_id WHERE c.status='granted' AND c.policy_version='1' AND u.is_active),
 (SELECT count(*) FROM public.users WHERE is_active)
$$;
REVOKE ALL ON FUNCTION studio_product_usage_consent_coverage() FROM PUBLIC;
-- Grant SELECT, INSERT, UPDATE only to the dedicated analytics service login.
-- Membership lookup additionally needs users(id,is_active), tenant_members.
