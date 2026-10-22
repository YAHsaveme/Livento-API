SET LOCAL lock_timeout = '5s';
-- Intentionally retain owning profiles and immutable receipts. Rollback must
-- never erase declared classification or security evidence. A future explicit
-- archival migration may retire them after reviewed export/retention handling.
DO $mig$
DECLARE
 owner_role text := 'platform_admin_view_' || left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16);
 migrator text := current_user;
BEGIN
 EXECUTE format('GRANT %I TO %I WITH SET TRUE',owner_role,migrator);
 EXECUTE format('SET ROLE %I',owner_role);
 DROP VIEW IF EXISTS public.platform_admin_customer_support_context_v1;
 DROP VIEW IF EXISTS public.platform_admin_workspace_context_v1;
 DROP VIEW IF EXISTS public.platform_admin_business_profiles_v1;
 EXECUTE format('SET ROLE %I',migrator);
 -- Only migration-71-added access is removed. In particular, stream_sessions
 -- tenant_id (51) and customer_feedback user_id (65) remain needed by earlier views.
 DROP POLICY IF EXISTS platform_admin_customer_context_select ON public.stream_sessions;
 DROP POLICY IF EXISTS platform_admin_customer_context_select ON public.customer_feedback;
 EXECUTE format('REVOKE SELECT (tenant_id,account_kind,organization_kind,operating_scale,provenance,version,updated_at) ON public.customer_business_profiles FROM %I',owner_role);
 EXECUTE format('REVOKE SELECT (actual_start_at) ON public.stream_sessions FROM %I',owner_role);
 EXECUTE format('REVOKE SELECT (updated_at) ON public.users FROM %I',owner_role);
 EXECUTE format('REVOKE SELECT (user_id) ON public.customer_inquiries, public.support_conversations FROM %I',owner_role);
 EXECUTE format('REVOKE %I FROM %I',owner_role,migrator);
END $mig$;
-- Keep the expanded route constraint: historical audit rows remain valid.
