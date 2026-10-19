SET LOCAL lock_timeout = '5s';
-- Owning customer-domain metadata attaches to workspaces, never person rows.
-- No backfill from names, plans, membership counts, revenue or usage.
CREATE TABLE IF NOT EXISTS public.customer_business_profiles (
 tenant_id uuid PRIMARY KEY REFERENCES public.tenants(id) ON DELETE RESTRICT,
 account_kind varchar(16) NOT NULL DEFAULT 'unknown' CHECK (account_kind IN ('individual','organization','unknown')),
 organization_kind varchar(16) NOT NULL DEFAULT 'unknown' CHECK (organization_kind IN ('retail_shop','business','other','unknown')),
 operating_scale varchar(16) NOT NULL DEFAULT 'unknown' CHECK (operating_scale IN ('solo','micro','small','medium','large','enterprise','unknown')),
 provenance varchar(24) NOT NULL DEFAULT 'unknown' CHECK (provenance IN ('self_declared','operator_verified','imported_verified','unknown')),
 version bigint NOT NULL DEFAULT 1 CHECK (version > 0),
 updated_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP CHECK (isfinite(updated_at)),
 CHECK (account_kind='organization' OR organization_kind='unknown'),
 CHECK (account_kind<>'unknown' OR operating_scale='unknown'),
 CHECK (provenance<>'unknown' OR (account_kind='unknown' AND organization_kind='unknown' AND operating_scale='unknown'))
);
-- Successful owner mutations and exact retry receipts are one atomic record.
-- Enum-only DTO result, hashed request, UUID key; no notes or raw request body.
CREATE TABLE IF NOT EXISTS public.customer_management_commands (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 operator_subject_id uuid NOT NULL,
 session_jti uuid NOT NULL,
 idempotency_key uuid NOT NULL,
 target_id uuid NOT NULL,
 command varchar(16) NOT NULL CHECK (command IN ('business_profile','account_state')),
 purpose varchar(24) NOT NULL CHECK (purpose IN ('classification_review','account_security','customer_request','policy_violation')),
 request_hash bytea NOT NULL CHECK (octet_length(request_hash)=32),
 result jsonb NOT NULL CHECK (jsonb_typeof(result)='object' AND octet_length(result::text)<=1024),
 recorded_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP,
 UNIQUE(operator_subject_id,idempotency_key),
 CHECK (
  (command='business_profile' AND purpose='classification_review'
   AND result ?& ARRAY['account_kind','organization_kind','operating_scale','provenance','version','updated_at']
   AND result - ARRAY['account_kind','organization_kind','operating_scale','provenance','version','updated_at']='{}'::jsonb
   AND result->>'account_kind' IN ('individual','organization','unknown')
   AND result->>'organization_kind' IN ('retail_shop','business','other','unknown')
   AND result->>'operating_scale' IN ('solo','micro','small','medium','large','enterprise','unknown')
   AND result->>'provenance' IN ('self_declared','operator_verified','imported_verified','unknown')
   AND jsonb_typeof(result->'version')='number' AND jsonb_typeof(result->'updated_at')='string')
  OR (command='account_state' AND purpose IN ('account_security','customer_request','policy_violation')
   AND result ?& ARRAY['active','updated_at'] AND result - ARRAY['active','updated_at']='{}'::jsonb
   AND jsonb_typeof(result->'active')='boolean' AND jsonb_typeof(result->'updated_at')='string')
 )
);
DROP TRIGGER IF EXISTS customer_management_commands_no_edit ON public.customer_management_commands;
DROP TRIGGER IF EXISTS customer_management_commands_no_truncate ON public.customer_management_commands;
CREATE TRIGGER customer_management_commands_no_edit BEFORE UPDATE OR DELETE ON public.customer_management_commands
 FOR EACH ROW EXECUTE FUNCTION public.platform_admin_audit_append_only();
CREATE TRIGGER customer_management_commands_no_truncate BEFORE TRUNCATE ON public.customer_management_commands
 FOR EACH STATEMENT EXECUTE FUNCTION public.platform_admin_audit_append_only();

-- Acquire SET membership before replacing already-owned views on replay.
DO $owner$
DECLARE owner_role text := 'platform_admin_view_' || left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16);
BEGIN
 IF NOT EXISTS(SELECT 1 FROM pg_roles WHERE rolname=owner_role AND NOT(rolcanlogin OR rolsuper OR rolbypassrls OR rolcreaterole OR rolcreatedb OR rolreplication)) THEN RAISE EXCEPTION 'missing or unsafe platform admin view owner'; END IF;
 EXECUTE format('GRANT %I TO %I WITH SET TRUE',owner_role,current_user);
END $owner$;
CREATE OR REPLACE VIEW public.platform_admin_business_profiles_v1 WITH (security_barrier=true) AS
 SELECT t.id AS tenant_id,coalesce(p.account_kind,'unknown') AS account_kind,
 coalesce(p.organization_kind,'unknown') AS organization_kind,coalesce(p.operating_scale,'unknown') AS operating_scale,
 coalesce(p.provenance,'unknown') AS provenance,coalesce(p.version,0) AS version,p.updated_at
 FROM public.tenants t LEFT JOIN public.customer_business_profiles p ON p.tenant_id=t.id;

-- Only counts and authoritative lifecycle timestamps; titles, contact text,
-- conversations and platform credentials never enter these projections.
CREATE OR REPLACE VIEW public.platform_admin_workspace_context_v1 WITH (security_barrier=true) AS
 SELECT t.id AS tenant_id,
 (SELECT count(*) FROM public.stream_sessions s WHERE s.tenant_id=t.id AND s.actual_start_at IS NOT NULL AND isfinite(s.actual_start_at) AND s.actual_start_at<=CURRENT_TIMESTAMP) AS started_sessions,
 (SELECT max(s.actual_start_at) FROM public.stream_sessions s WHERE s.tenant_id=t.id AND isfinite(s.actual_start_at) AND s.actual_start_at<=CURRENT_TIMESTAMP) AS last_started_at
 FROM public.tenants t;
CREATE OR REPLACE VIEW public.platform_admin_customer_support_context_v1 WITH (security_barrier=true) AS
 SELECT u.id AS user_id,u.updated_at AS account_state_updated_at,
 (SELECT count(*) FROM public.customer_inquiries i WHERE i.user_id=u.id) AS inquiries,
 (SELECT count(*) FROM public.support_conversations c WHERE c.user_id=u.id) AS conversations,
 (SELECT count(*) FROM public.customer_feedback f WHERE f.user_id=u.id) AS feedback
 FROM public.users u;

DO $mig$
DECLARE
 suffix text := left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16);
 owner_role text := 'platform_admin_view_' || suffix;
 reader_role text := 'platform_admin_read_' || suffix;
 migrator text := current_user;
 obj text;
 grant_entry record;
BEGIN
 IF (SELECT count(*) FROM pg_roles WHERE rolname IN (owner_role,reader_role) AND NOT (rolcanlogin OR rolsuper OR rolbypassrls OR rolcreaterole OR rolcreatedb OR rolreplication))<>2 THEN RAISE EXCEPTION 'missing or unsafe platform admin roles'; END IF;
 -- Remove creator default ACLs and replay-time table AND column grants.
 FOREACH obj IN ARRAY ARRAY['customer_business_profiles','customer_management_commands','platform_admin_business_profiles_v1','platform_admin_workspace_context_v1','platform_admin_customer_support_context_v1'] LOOP
  EXECUTE format('REVOKE ALL ON public.%I FROM PUBLIC',obj);
  FOR grant_entry IN SELECT DISTINCT r.rolname FROM pg_class c CROSS JOIN LATERAL aclexplode(c.relacl) a JOIN pg_roles r ON r.oid=a.grantee WHERE c.oid=to_regclass('public.'||obj) AND a.grantee<>c.relowner LOOP
   EXECUTE format('REVOKE ALL ON public.%I FROM %I',obj,grant_entry.rolname);
  END LOOP;
  FOR grant_entry IN SELECT a.attname,CASE WHEN x.grantee=0 THEN 'PUBLIC' ELSE quote_ident(r.rolname) END AS grantee_sql FROM pg_attribute a JOIN pg_class c ON c.oid=a.attrelid CROSS JOIN LATERAL aclexplode(a.attacl) x LEFT JOIN pg_roles r ON r.oid=x.grantee WHERE c.oid=to_regclass('public.'||obj) AND a.attnum>0 AND NOT a.attisdropped AND x.grantee<>c.relowner LOOP
   EXECUTE format('REVOKE ALL (%I) ON public.%I FROM %s',grant_entry.attname,obj,grant_entry.grantee_sql);
  END LOOP;
 END LOOP;
 EXECUTE format('GRANT SELECT (tenant_id,account_kind,organization_kind,operating_scale,provenance,version,updated_at) ON public.customer_business_profiles TO %I',owner_role);
 EXECUTE format('GRANT SELECT (tenant_id,actual_start_at) ON public.stream_sessions TO %I',owner_role);
 EXECUTE format('GRANT SELECT (updated_at) ON public.users TO %I',owner_role);
 EXECUTE format('GRANT SELECT (user_id) ON public.customer_inquiries, public.support_conversations, public.customer_feedback TO %I',owner_role);
 DROP POLICY IF EXISTS platform_admin_customer_context_select ON public.stream_sessions;
 EXECUTE format('CREATE POLICY platform_admin_customer_context_select ON public.stream_sessions FOR SELECT TO %I USING (true)',owner_role);
 DROP POLICY IF EXISTS platform_admin_customer_context_select ON public.customer_feedback;
 EXECUTE format('CREATE POLICY platform_admin_customer_context_select ON public.customer_feedback FOR SELECT TO %I USING (true)',owner_role);
 EXECUTE format('GRANT %I TO %I WITH SET TRUE',owner_role,migrator);
 EXECUTE format('GRANT CREATE ON SCHEMA public TO %I',owner_role);
 FOREACH obj IN ARRAY ARRAY['platform_admin_business_profiles_v1','platform_admin_workspace_context_v1','platform_admin_customer_support_context_v1'] LOOP
  EXECUTE format('ALTER VIEW public.%I OWNER TO %I',obj,owner_role);
  EXECUTE format('GRANT SELECT ON public.%I TO %I',obj,reader_role);
 END LOOP;
 EXECUTE format('REVOKE CREATE ON SCHEMA public FROM %I',owner_role);
 EXECUTE format('REVOKE %I FROM %I',owner_role,migrator);
END $mig$;
ALTER TABLE public.platform_admin_audit DROP CONSTRAINT platform_admin_audit_route_check,
 ADD CONSTRAINT platform_admin_audit_route_check CHECK (route IN ('authoring-settings', 'credit-commands', 'credit-summary', 'dashboard','overview','users','revenue','merchants','audit-security','analytics-web','analytics-studio','analytics-realtime','analytics-geography','data-quality','feedback-summary','feedback-list','survey-contacts','me','logout','fx','contacts-reveal','customer-detail','customer-profile','customer-state','unknown'));
