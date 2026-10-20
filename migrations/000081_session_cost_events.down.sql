SET LOCAL lock_timeout = '5s';
-- Evidence is never discarded silently: refuse (changing nothing) while any cost event or costs audit row exists.
-- In production keep the additive table and roll the application back instead.
DO $mig$
DECLARE
    suffix text := left(encode(sha256(convert_to(current_database(), 'UTF8')), 'hex'), 16);
    owner_role text := 'platform_admin_view_' || suffix;
    migrator text := current_user;
    has_rows boolean := false;
BEGIN
    IF EXISTS (SELECT 1 FROM public.platform_admin_audit WHERE route = 'costs-sessions') THEN
        RAISE EXCEPTION 'platform admin costs-sessions audit evidence exists; downgrade refused';
    END IF;
    -- Dynamic so the downgrade also runs where the table was never created (the ordered chain replays).
    IF to_regclass('public.session_cost_events') IS NOT NULL THEN
        EXECUTE 'SELECT EXISTS (SELECT 1 FROM public.session_cost_events)' INTO has_rows;
    END IF;
    IF has_rows THEN
        RAISE EXCEPTION 'session_cost_events holds cost evidence; downgrade refused';
    END IF;
    EXECUTE format('GRANT %I TO %I WITH SET TRUE', owner_role, migrator);
    EXECUTE format('GRANT CREATE ON SCHEMA public TO %I', owner_role);
    EXECUTE format('SET ROLE %I', owner_role);
    DROP VIEW IF EXISTS public.platform_admin_session_costs_v1;
    EXECUTE format('SET ROLE %I', migrator);
    DROP POLICY IF EXISTS platform_admin_session_costs_select ON public.session_cost_events;
    EXECUTE format('REVOKE SELECT (actual_end_at) ON public.stream_sessions FROM %I', owner_role);
    EXECUTE format('REVOKE CREATE ON SCHEMA public FROM %I', owner_role);
    EXECUTE format('REVOKE %I FROM %I', owner_role, migrator);
END $mig$;
DROP INDEX IF EXISTS public.idx_stream_sessions_actual_start;
DROP TABLE IF EXISTS public.session_cost_events;
ALTER TABLE public.platform_admin_audit
    DROP CONSTRAINT platform_admin_audit_route_check,
    ADD CONSTRAINT platform_admin_audit_route_check CHECK (route IN ('authoring-settings', 'credit-commands', 'credit-summary', 'dashboard','overview','users','revenue','merchants','audit-security','analytics-web','analytics-studio','analytics-realtime','analytics-geography','data-quality','feedback-summary','feedback-list','survey-contacts','me','logout','fx','contacts-reveal','customer-detail','customer-profile','customer-state','support-list','support-detail','support-history','support-summary','support-command','operations-communications','revenue-orders','unknown'));
