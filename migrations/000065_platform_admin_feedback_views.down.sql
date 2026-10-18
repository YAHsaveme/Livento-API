DO $mig$
DECLARE
    owner_role text := 'platform_admin_view_' || left(encode(sha256(convert_to(current_database(), 'UTF8')), 'hex'), 16);
    migrator text := current_user;
BEGIN
    EXECUTE format('GRANT %I TO %I WITH SET TRUE', owner_role, migrator);
    EXECUTE format('SET ROLE %I', owner_role);
    DROP VIEW IF EXISTS public.platform_admin_feedback_v1, public.platform_admin_survey_eligible_v1;
    EXECUTE format('SET ROLE %I', migrator);
    EXECUTE format('REVOKE SELECT (id, user_id, tenant_id, category, rating, message, allow_follow_up, status, source, created_at) ON public.customer_feedback FROM %I', owner_role);
    EXECUTE format('REVOKE %I FROM %I', owner_role, migrator);
END $mig$;
