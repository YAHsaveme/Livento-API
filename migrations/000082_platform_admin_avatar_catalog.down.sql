SET LOCAL lock_timeout = '5s';
-- golang-migrate marks a version dirty before it runs down SQL, so this migration must never refuse evidence. When
-- history or the new audit-route rows exist, preserve them (and their append-only guard) and leave the extended CHECK
-- in place. The re-creatable catalog guards, RLS policies and all restricted-role grants are still removed.
DO $mig$
DECLARE
    avatar_role text := 'platform_admin_avatars_' || left(encode(sha256(convert_to(current_database(), 'UTF8')), 'hex'), 16);
    has_audit boolean := EXISTS (SELECT 1 FROM public.platform_admin_audit WHERE route IN ('avatars', 'avatar-commands'));
    has_history boolean := false;
BEGIN
    IF to_regclass('public.avatar_catalog_history') IS NOT NULL THEN
        SELECT EXISTS (SELECT 1 FROM public.avatar_catalog_history) INTO has_history;
    END IF;
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = avatar_role) THEN
        EXECUTE format('REVOKE USAGE ON SCHEMA public FROM %I', avatar_role);
        EXECUTE format('REVOKE SELECT ON public.avatar_catalog FROM %I', avatar_role);
        EXECUTE format('REVOKE INSERT (slug, display_name, gender, language, thumbnail_url, kind, provider_ref, suggested_voice_id, sample_line, tier, status, sort_order, min_plan_code) ON public.avatar_catalog FROM %I', avatar_role);
        EXECUTE format('REVOKE UPDATE (display_name, gender, language, thumbnail_url, kind, provider_ref, suggested_voice_id, sample_line, tier, status, sort_order, min_plan_code) ON public.avatar_catalog FROM %I', avatar_role);
        EXECUTE format('REVOKE SELECT, INSERT ON public.avatar_catalog_history FROM %I', avatar_role);
        EXECUTE format('REVOKE USAGE ON SEQUENCE public.avatar_catalog_history_id_seq FROM %I', avatar_role);
        EXECUTE format('REVOKE SELECT (code) ON public.service_plans FROM %I', avatar_role);
    END IF;

    DROP POLICY IF EXISTS avatar_catalog_platform_admin_select ON public.avatar_catalog;
    DROP POLICY IF EXISTS avatar_catalog_platform_admin_insert ON public.avatar_catalog;
    DROP POLICY IF EXISTS avatar_catalog_platform_admin_update ON public.avatar_catalog;
    ALTER TABLE public.avatar_catalog DISABLE ROW LEVEL SECURITY;

    DROP TRIGGER IF EXISTS avatar_catalog_guard_last_active ON public.avatar_catalog;
    DROP TRIGGER IF EXISTS avatar_catalog_no_truncate ON public.avatar_catalog;
    DROP TRIGGER IF EXISTS avatar_catalog_no_delete ON public.avatar_catalog;
    DROP TRIGGER IF EXISTS avatar_catalog_guard_update ON public.avatar_catalog;
    DROP FUNCTION IF EXISTS public.avatar_catalog_guard_last_active();
    DROP FUNCTION IF EXISTS public.avatar_catalog_no_delete();
    DROP FUNCTION IF EXISTS public.avatar_catalog_guard_update();

    IF has_audit OR has_history THEN
        RAISE NOTICE 'avatar admin rollback preserved audit/history evidence; rerun 000082 up to restore guards and grants';
        RETURN;
    END IF;

    DROP TABLE IF EXISTS public.avatar_catalog_history;
    DROP FUNCTION IF EXISTS public.avatar_catalog_history_append_only();
    ALTER TABLE public.platform_admin_audit
        DROP CONSTRAINT platform_admin_audit_route_check,
        ADD CONSTRAINT platform_admin_audit_route_check CHECK (route IN ('authoring-settings', 'credit-commands', 'credit-summary', 'dashboard','overview','users','revenue','merchants','audit-security','analytics-web','analytics-studio','analytics-realtime','analytics-geography','data-quality','feedback-summary','feedback-list','survey-contacts','me','logout','fx','contacts-reveal','customer-detail','customer-profile','customer-state','support-list','support-detail','support-history','support-summary','support-command','operations-communications','revenue-orders','costs-sessions','unknown'));
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = avatar_role) THEN
        -- A provisioned LOGIN role is normally a member of this group. DROP ROLE refuses to remove a role
        -- with members (or any other dependency), so preserve it and let the down migration finish cleanly.
        IF EXISTS (
            SELECT 1
            FROM pg_auth_members m
            JOIN pg_roles r ON r.oid = m.roleid
            WHERE r.rolname = avatar_role
        ) THEN
            RAISE NOTICE 'avatar admin rollback retained group role % because it still has members', avatar_role;
        ELSE
            BEGIN
                EXECUTE format('DROP ROLE %I', avatar_role);
            EXCEPTION WHEN OTHERS THEN
                RAISE NOTICE 'avatar admin rollback retained group role % because DROP ROLE was blocked: %', avatar_role, SQLERRM;
            END;
        END IF;
    END IF;
END $mig$;
