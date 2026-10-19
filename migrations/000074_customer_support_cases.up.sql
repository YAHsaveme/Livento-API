SET LOCAL lock_timeout = '5s';
-- Case metadata extends canonical migration-18 support assets. No message copy.
CREATE TABLE public.customer_support_cases (
 id uuid PRIMARY KEY,
 requester_id uuid NOT NULL REFERENCES public.users(id) ON DELETE RESTRICT,
 tenant_id uuid REFERENCES public.tenants(id) ON DELETE RESTRICT,
 inquiry_id uuid REFERENCES public.customer_inquiries(id) ON DELETE RESTRICT,
 conversation_id uuid REFERENCES public.support_conversations(id) ON DELETE RESTRICT,
 feedback_id uuid REFERENCES public.customer_feedback(id) ON DELETE RESTRICT,
 category text NOT NULL CHECK (category IN ('product','livestream','ai_quality','billing','usability','support','other')),
 priority text NOT NULL CHECK (priority IN ('low','normal','high','urgent')),
 status text NOT NULL CHECK (status IN ('new','open','pending','resolved','closed')),
 assignee uuid,
 title text NOT NULL CHECK (char_length(title) BETWEEN 1 AND 160),
 summary text NOT NULL CHECK (char_length(summary) BETWEEN 1 AND 1000),
 internal_context text NOT NULL DEFAULT '' CHECK (char_length(internal_context)<=1000),
 version bigint NOT NULL CHECK (version>0),
 created_at timestamptz NOT NULL CHECK (isfinite(created_at)),
 updated_at timestamptz NOT NULL CHECK (isfinite(updated_at) AND updated_at>=created_at),
 resolved_at timestamptz CHECK (isfinite(resolved_at) AND resolved_at>=created_at AND resolved_at<=updated_at),
 resolution_code text NOT NULL DEFAULT '' CHECK (resolution_code IN ('','solved','duplicate','unable_to_reproduce','customer_confirmed','other')),
 resolution_summary text NOT NULL DEFAULT '' CHECK (char_length(resolution_summary)<=1000),
 CHECK (num_nonnulls(inquiry_id,conversation_id,feedback_id)<=1),
 CHECK ((status IN ('resolved','closed') AND resolved_at IS NOT NULL AND resolution_code<>'' AND char_length(resolution_summary)>0)
     OR (status IN ('new','open','pending') AND resolved_at IS NULL AND resolution_code='' AND resolution_summary='')),
 CHECK ((title || summary || internal_context || resolution_summary) !~ '[[:cntrl:]<>]')
);
CREATE UNIQUE INDEX customer_support_feedback_once ON public.customer_support_cases(feedback_id) WHERE feedback_id IS NOT NULL;
CREATE UNIQUE INDEX customer_support_inquiry_once ON public.customer_support_cases(inquiry_id) WHERE inquiry_id IS NOT NULL;
CREATE UNIQUE INDEX customer_support_conversation_once ON public.customer_support_cases(conversation_id) WHERE conversation_id IS NOT NULL;
CREATE INDEX customer_support_queue ON public.customer_support_cases(status,priority,updated_at DESC,id);
CREATE INDEX customer_support_requester ON public.customer_support_cases(requester_id,created_at DESC,id);
CREATE INDEX customer_support_assignee ON public.customer_support_cases(assignee,status,updated_at DESC,id);

-- A second enforcement boundary for origin ownership/consent and lifecycle.
CREATE FUNCTION public.customer_support_case_guard() RETURNS trigger LANGUAGE plpgsql SET search_path = pg_catalog, pg_temp AS $guard$
BEGIN
 IF TG_OP='INSERT' THEN
  IF NEW.version<>1 OR NEW.status<>'new' THEN RAISE EXCEPTION 'invalid support state' USING ERRCODE='23514'; END IF;
 ELSE
  IF OLD.status='closed' OR NEW.version<>OLD.version+1 OR NEW.requester_id<>OLD.requester_id OR NEW.tenant_id IS DISTINCT FROM OLD.tenant_id
    OR NEW.created_at<>OLD.created_at OR NEW.id<>OLD.id OR NEW.category<>OLD.category
    OR NEW.title<>OLD.title OR NEW.summary<>OLD.summary OR NEW.internal_context<>OLD.internal_context THEN
   RAISE EXCEPTION 'invalid support change' USING ERRCODE='23514';
  END IF;
  IF NEW.status<>OLD.status AND NOT ((OLD.status='new' AND NEW.status='open') OR (OLD.status='open' AND NEW.status='pending') OR (OLD.status='pending' AND NEW.status='resolved') OR (OLD.status='resolved' AND NEW.status='closed')) THEN
   RAISE EXCEPTION 'invalid support transition' USING ERRCODE='23514';
  END IF;
  IF OLD.resolved_at IS NOT NULL AND (NEW.resolved_at IS DISTINCT FROM OLD.resolved_at OR NEW.resolution_code<>OLD.resolution_code OR NEW.resolution_summary<>OLD.resolution_summary) THEN RAISE EXCEPTION 'immutable resolution' USING ERRCODE='23514'; END IF;
  IF num_nonnulls(OLD.inquiry_id,OLD.conversation_id,OLD.feedback_id)>0 AND (NEW.inquiry_id IS DISTINCT FROM OLD.inquiry_id OR NEW.conversation_id IS DISTINCT FROM OLD.conversation_id OR NEW.feedback_id IS DISTINCT FROM OLD.feedback_id) THEN RAISE EXCEPTION 'immutable origin' USING ERRCODE='23514'; END IF;
 END IF;
 -- Locks serialize link/conversion against consent and identity changes.
 IF TG_OP='INSERT' OR NEW.inquiry_id IS DISTINCT FROM OLD.inquiry_id OR NEW.conversation_id IS DISTINCT FROM OLD.conversation_id OR NEW.feedback_id IS DISTINCT FROM OLD.feedback_id THEN
  IF NEW.tenant_id IS NOT NULL THEN
   PERFORM 1 FROM public.tenant_members WHERE tenant_id=NEW.tenant_id AND user_id=NEW.requester_id FOR SHARE;
   IF NOT FOUND THEN RAISE EXCEPTION 'invalid support workspace' USING ERRCODE='23514'; END IF;
  END IF;
  IF NEW.inquiry_id IS NOT NULL THEN
   PERFORM 1 FROM public.customer_inquiries WHERE id=NEW.inquiry_id AND user_id=NEW.requester_id FOR SHARE;
   IF NOT FOUND THEN RAISE EXCEPTION 'invalid support origin' USING ERRCODE='23514'; END IF;
  END IF;
  IF NEW.conversation_id IS NOT NULL THEN
   PERFORM 1 FROM public.support_conversations WHERE id=NEW.conversation_id AND user_id=NEW.requester_id FOR SHARE;
   IF NOT FOUND THEN RAISE EXCEPTION 'invalid support origin' USING ERRCODE='23514'; END IF;
  END IF;
  IF NEW.feedback_id IS NOT NULL THEN
   PERFORM 1 FROM public.customer_feedback WHERE id=NEW.feedback_id AND user_id=NEW.requester_id AND tenant_id=NEW.tenant_id AND allow_follow_up FOR SHARE;
   IF NOT FOUND THEN RAISE EXCEPTION 'support follow-up denied' USING ERRCODE='23514'; END IF;
  END IF;
 END IF;
 RETURN NEW;
END $guard$;
REVOKE ALL ON FUNCTION public.customer_support_case_guard() FROM PUBLIC;
CREATE TRIGGER customer_support_case_guard BEFORE INSERT OR UPDATE ON public.customer_support_cases FOR EACH ROW EXECUTE FUNCTION public.customer_support_case_guard();

CREATE TABLE public.customer_support_case_events (
 case_id uuid NOT NULL REFERENCES public.customer_support_cases(id) ON DELETE RESTRICT,
 version bigint NOT NULL CHECK (version>0),
 kind text NOT NULL CHECK (kind IN ('create','link','assign','priority','status')),
 operator_subject uuid NOT NULL,
 session_jti uuid NOT NULL,
 status text NOT NULL CHECK (status IN ('new','open','pending','resolved','closed')),
 priority text NOT NULL CHECK (priority IN ('low','normal','high','urgent')),
 assignee uuid,
 resolution_code text NOT NULL CHECK (resolution_code IN ('','solved','duplicate','unable_to_reproduce','customer_confirmed','other')),
 created_at timestamptz NOT NULL CHECK (isfinite(created_at)),
 PRIMARY KEY(case_id,version)
);
-- Atomic replay snapshots are metadata, not conversation/message content or audit text.
CREATE TABLE public.customer_support_command_receipts (
 operator_subject uuid NOT NULL,
 session_jti uuid NOT NULL,
 idempotency_key uuid NOT NULL,
 request_hash bytea NOT NULL CHECK (octet_length(request_hash)=32),
 result jsonb NOT NULL CHECK (jsonb_typeof(result)='object' AND octet_length(result::text)<=16384),
 recorded_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP,
 PRIMARY KEY(operator_subject,idempotency_key)
);
CREATE TRIGGER customer_support_events_no_edit BEFORE UPDATE OR DELETE ON public.customer_support_case_events FOR EACH ROW EXECUTE FUNCTION public.platform_admin_audit_append_only();
CREATE TRIGGER customer_support_events_no_truncate BEFORE TRUNCATE ON public.customer_support_case_events FOR EACH STATEMENT EXECUTE FUNCTION public.platform_admin_audit_append_only();
CREATE TRIGGER customer_support_receipts_no_edit BEFORE UPDATE OR DELETE ON public.customer_support_command_receipts FOR EACH ROW EXECUTE FUNCTION public.platform_admin_audit_append_only();
CREATE TRIGGER customer_support_receipts_no_truncate BEFORE TRUNCATE ON public.customer_support_command_receipts FOR EACH STATEMENT EXECUTE FUNCTION public.platform_admin_audit_append_only();
-- Canonical customer-service connections use the owning source-table role.
-- Preserve its ACLs below and ordinary owner RLS bypass (no FORCE RLS).
-- Admin view-owner policies are SELECT-only and never authorize owner writes.
ALTER TABLE public.customer_support_cases ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.customer_support_case_events ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.customer_support_command_receipts ENABLE ROW LEVEL SECURITY;

CREATE VIEW public.platform_admin_support_cases_v1 WITH (security_barrier=true) AS
 SELECT id,requester_id,tenant_id,inquiry_id,conversation_id,feedback_id,category,priority,status,assignee,title,summary,internal_context,version,created_at,updated_at,resolved_at,resolution_code,resolution_summary FROM public.customer_support_cases;
CREATE VIEW public.platform_admin_support_events_v1 WITH (security_barrier=true) AS
 SELECT case_id,version,kind,operator_subject,status,priority,assignee,resolution_code,created_at FROM public.customer_support_case_events;
DO $acl$
DECLARE
 suffix text := left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16);
 owner_role text := 'platform_admin_view_' || suffix;
 reader_role text := 'platform_admin_read_' || suffix;
 obj text;
 acl record;
BEGIN
 IF (SELECT count(*) FROM pg_roles WHERE rolname IN (owner_role,reader_role) AND NOT(rolcanlogin OR rolsuper OR rolbypassrls OR rolcreaterole OR rolcreatedb OR rolreplication))<>2 THEN RAISE EXCEPTION 'missing or unsafe admin roles'; END IF;
 FOREACH obj IN ARRAY ARRAY['customer_support_cases','customer_support_case_events','customer_support_command_receipts','platform_admin_support_cases_v1','platform_admin_support_events_v1'] LOOP
  EXECUTE format('REVOKE ALL ON public.%I FROM PUBLIC',obj);
  FOR acl IN SELECT DISTINCT r.rolname FROM pg_class c CROSS JOIN LATERAL aclexplode(c.relacl) a JOIN pg_roles r ON r.oid=a.grantee WHERE c.oid=to_regclass('public.'||obj) AND a.grantee<>c.relowner LOOP
   EXECUTE format('REVOKE ALL ON public.%I FROM %I',obj,acl.rolname);
  END LOOP;
 END LOOP;
 EXECUTE format('GRANT SELECT(id,requester_id,tenant_id,inquiry_id,conversation_id,feedback_id,category,priority,status,assignee,title,summary,internal_context,version,created_at,updated_at,resolved_at,resolution_code,resolution_summary) ON public.customer_support_cases TO %I',owner_role);
 EXECUTE format('GRANT SELECT(case_id,version,kind,operator_subject,status,priority,assignee,resolution_code,created_at) ON public.customer_support_case_events TO %I',owner_role);
 EXECUTE format('CREATE POLICY platform_admin_support_read ON public.customer_support_cases FOR SELECT TO %I USING(true)',owner_role);
 EXECUTE format('CREATE POLICY platform_admin_support_read ON public.customer_support_case_events FOR SELECT TO %I USING(true)',owner_role);
 EXECUTE format('GRANT %I TO %I WITH SET TRUE',owner_role,current_user);
 EXECUTE format('GRANT CREATE ON SCHEMA public TO %I',owner_role);
 FOREACH obj IN ARRAY ARRAY['platform_admin_support_cases_v1','platform_admin_support_events_v1'] LOOP
  EXECUTE format('ALTER VIEW public.%I OWNER TO %I',obj,owner_role);
  EXECUTE format('GRANT SELECT ON public.%I TO %I',obj,reader_role);
 END LOOP;
 EXECUTE format('REVOKE CREATE ON SCHEMA public FROM %I',owner_role);
 EXECUTE format('REVOKE %I FROM %I',owner_role,current_user);
END $acl$;
ALTER TABLE public.platform_admin_audit DROP CONSTRAINT platform_admin_audit_route_check,
 ADD CONSTRAINT platform_admin_audit_route_check CHECK (route IN ('authoring-settings', 'credit-commands', 'credit-summary', 'dashboard','overview','users','revenue','merchants','audit-security','analytics-web','analytics-studio','analytics-realtime','analytics-geography','data-quality','feedback-summary','feedback-list','survey-contacts','me','logout','fx','contacts-reveal','customer-detail','customer-profile','customer-state','support-list','support-detail','support-history','support-summary','support-command','unknown'));
