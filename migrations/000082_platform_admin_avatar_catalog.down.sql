SET LOCAL lock_timeout = '5s';
-- Evidence is never discarded silently: refuse (changing nothing) while any avatar history or avatar audit row exists.
-- In production keep the additive objects, switch the flag off and roll the application back. The NOLOGIN group role is kept
-- (a login may still be a member), like the settings and commands roles.
DO $mig$
DECLARE
    avatar_role text := 'platform_admin_avatars_' || left(encode(sha256(convert_to(current_database(), 'UTF8')), 'hex'), 16);
BEGIN
    IF EXISTS (SELECT 1 FROM public.platform_admin_audit WHERE route IN ('avatars', 'avatar-commands')) THEN
        RAISE EXCEPTION 'platform admin avatar audit evidence exists; downgrade refused';
    END IF;
    IF EXISTS (SELECT 1 FROM public.avatar_catalog_history) THEN
        RAISE EXCEPTION 'avatar_catalog_history holds change evidence; downgrade refused';
    END IF;
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = avatar_role) THEN
        EXECUTE format('REVOKE SELECT ON public.avatar_catalog FROM %I', avatar_role);
        EXECUTE format('REVOKE INSERT (slug, display_name, gender, language, thumbnail_url, kind, provider_ref, suggested_voice_id, sample_line, tier, status, sort_order, min_plan_code) ON public.avatar_catalog FROM %I', avatar_role);
        EXECUTE format('REVOKE UPDATE (display_name, gender, language, thumbnail_url, kind, provider_ref, suggested_voice_id, sample_line, tier, status, sort_order, min_plan_code) ON public.avatar_catalog FROM %I', avatar_role);
        EXECUTE format('REVOKE SELECT (code) ON public.service_plans FROM %I', avatar_role);
    END IF;
END $mig$;
DROP TRIGGER IF EXISTS avatar_catalog_no_truncate ON public.avatar_catalog;
DROP TRIGGER IF EXISTS avatar_catalog_no_delete ON public.avatar_catalog;
DROP TRIGGER IF EXISTS avatar_catalog_guard_update ON public.avatar_catalog;
DROP FUNCTION IF EXISTS public.avatar_catalog_no_delete();
DROP FUNCTION IF EXISTS public.avatar_catalog_guard_update();
DROP TABLE IF EXISTS public.avatar_catalog_history;
DROP FUNCTION IF EXISTS public.avatar_catalog_history_append_only();
ALTER TABLE public.platform_admin_audit
    DROP CONSTRAINT platform_admin_audit_route_check,
    ADD CONSTRAINT platform_admin_audit_route_check CHECK (route IN ('authoring-settings', 'credit-commands', 'credit-summary', 'dashboard','overview','users','revenue','merchants','audit-security','analytics-web','analytics-studio','analytics-realtime','analytics-geography','data-quality','feedback-summary','feedback-list','survey-contacts','me','logout','fx','contacts-reveal','customer-detail','customer-profile','customer-state','support-list','support-detail','support-history','support-summary','support-command','operations-communications','revenue-orders','costs-sessions','unknown'));
