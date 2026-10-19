SET LOCAL lock_timeout = '5s';
DO $mig$
DECLARE
    owner_role text := 'platform_admin_view_' || left(encode(sha256(convert_to(current_database(), 'UTF8')), 'hex'), 16);
    migrator text := current_user;
BEGIN
    -- Up removed owner membership. Reacquire it only inside this transaction,
    -- then act as owner explicitly so a NOINHERIT migrator can also roll back.
    EXECUTE format('GRANT %I TO %I WITH SET TRUE', owner_role, migrator);
    EXECUTE format('SET ROLE %I', owner_role);
    DROP VIEW IF EXISTS public.platform_admin_customers_v1, public.platform_admin_customer_memberships_v1,
        public.platform_admin_revenue_v1, public.platform_admin_revenue_by_plan_v1,
        public.platform_admin_revenue_by_merchant_v1, public.platform_admin_growth_v1,
        public.platform_admin_audit_summary_v1;
    -- Created by 76 (contact isolation); its down leaves them because the view still uses them.
    DROP FUNCTION IF EXISTS public.platform_admin_mask_email(text), public.platform_admin_mask_phone(text), public.platform_admin_trim(text);
    EXECUTE format('SET ROLE %I', migrator);
    DROP POLICY IF EXISTS platform_admin_customer_business_select ON public.tenant_members;
    DROP POLICY IF EXISTS platform_admin_customer_business_select ON public.customer_subscriptions;
    DROP POLICY IF EXISTS platform_admin_customer_business_select ON public.payment_orders;
    EXECUTE format('REVOKE SELECT (id, full_name, email, is_active, created_at) ON public.users FROM %I', owner_role);
    EXECUTE format('REVOKE SELECT (user_id, phone_e164, phone_verified_at, survey_email_consent, survey_phone_consent, consent_updated_at) ON public.customer_contact_profiles FROM %I', owner_role);
    EXECUTE format('REVOKE SELECT (user_id, tenant_id, role, joined_at) ON public.tenant_members FROM %I', owner_role);
    EXECUTE format('REVOKE SELECT (name) ON public.tenants FROM %I', owner_role);
    EXECUTE format('REVOKE SELECT (tenant_id, plan_id, status, current_period_start, current_period_end) ON public.customer_subscriptions FROM %I', owner_role);
    EXECUTE format('REVOKE SELECT (id, code, name) ON public.service_plans FROM %I', owner_role);
    EXECUTE format('REVOKE SELECT (id, user_id, tenant_id, plan_id, status, amount_vnd, currency, created_at, paid_at) ON public.payment_orders FROM %I', owner_role);
    EXECUTE format('REVOKE SELECT (route, outcome, event_count, recorded_at) ON public.platform_admin_audit FROM %I', owner_role);
    EXECUTE format('REVOKE %I FROM %I', owner_role, migrator);
END $mig$;
