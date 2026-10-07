SET LOCAL lock_timeout = '5s';
DROP VIEW IF EXISTS public.platform_admin_business_cohorts_v1, public.platform_admin_business_lives_v1, public.platform_admin_business_credits_v1;
DROP POLICY IF EXISTS platform_admin_business_select ON public.platform_connections;
DO $mig$
DECLARE
    owner_role text := 'platform_admin_view_' || left(encode(sha256(convert_to(current_database(), 'UTF8')), 'hex'), 16);
BEGIN
    EXECUTE format('REVOKE SELECT (id, created_at) ON public.tenants FROM %I', owner_role);
    EXECUTE format('REVOKE SELECT (tenant_id, platform, created_at) ON public.platform_connections FROM %I', owner_role);
    EXECUTE format('REVOKE SELECT (platform) ON public.stream_sessions FROM %I', owner_role);
    EXECUTE format('REVOKE SELECT (generation, media_evidence_id) ON public.p0_media_sessions FROM %I', owner_role);
    EXECUTE format('REVOKE SELECT (first_ai_broadcast) ON public.ai_runtime_terminal_outcomes FROM %I', owner_role);
    EXECUTE format('REVOKE SELECT (tenant_id) ON public.live_credit_ledger_entries FROM %I', owner_role);
END $mig$;
