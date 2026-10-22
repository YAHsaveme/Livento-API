SET LOCAL lock_timeout = '5s';
-- Append-only evidence for explicit platform-administrator contact reveals.
-- Every column is an opaque identifier, a closed enum or a timestamp: there is
-- no free-text column, so a revealed email/phone (or any request content) can
-- never be stored here. Each reveal writes an 'authorized' row before the raw
-- read and one outcome row (disclosed/not_found/unavailable) before the value
-- leaves the service; both share disclosure_id.
CREATE TABLE IF NOT EXISTS public.platform_admin_contact_disclosure_audit (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    disclosure_id uuid NOT NULL,
    operator_subject_id uuid NOT NULL,
    session_jti uuid NOT NULL,
    customer_id uuid NOT NULL,
    contact_field varchar(8) NOT NULL CHECK (contact_field IN ('email', 'phone')),
    purpose varchar(24) NOT NULL CHECK (purpose IN ('customer_support', 'account_security', 'billing_support', 'compliance')),
    case_id uuid,
    outcome varchar(12) NOT NULL CHECK (outcome IN ('authorized', 'disclosed', 'not_found', 'unavailable')),
    recorded_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT platform_admin_contact_disclosure_audit_outcome_once UNIQUE (disclosure_id, outcome)
);
CREATE INDEX IF NOT EXISTS platform_admin_contact_disclosure_audit_customer_idx
    ON public.platform_admin_contact_disclosure_audit (customer_id, recorded_at);
-- Reuses the reviewed append-only trigger function from migration 51.
DROP TRIGGER IF EXISTS platform_admin_contact_disclosure_audit_no_edit ON public.platform_admin_contact_disclosure_audit;
DROP TRIGGER IF EXISTS platform_admin_contact_disclosure_audit_no_truncate ON public.platform_admin_contact_disclosure_audit;
CREATE TRIGGER platform_admin_contact_disclosure_audit_no_edit
    BEFORE UPDATE OR DELETE ON public.platform_admin_contact_disclosure_audit
    FOR EACH ROW EXECUTE FUNCTION public.platform_admin_audit_append_only();
CREATE TRIGGER platform_admin_contact_disclosure_audit_no_truncate
    BEFORE TRUNCATE ON public.platform_admin_contact_disclosure_audit
    FOR EACH STATEMENT EXECUTE FUNCTION public.platform_admin_audit_append_only();
REVOKE ALL ON public.platform_admin_contact_disclosure_audit FROM PUBLIC;
DO $mig$
DECLARE
    audit_role text := 'platform_admin_audit_' || left(encode(sha256(convert_to(current_database(), 'UTF8')), 'hex'), 16);
    grant_entry record;
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = audit_role AND NOT (rolcanlogin OR rolsuper OR rolbypassrls OR rolcreaterole OR rolcreatedb OR rolreplication)) THEN
        RAISE EXCEPTION 'missing or unsafe platform admin audit role';
    END IF;
    -- Creator default ACLs (and grants on an existing table during replay)
    -- must not expose disclosure evidence to unrelated roles. Table revokes do
    -- not remove column grants, so clear both before granting the contract.
    FOR grant_entry IN
        SELECT DISTINCT r.rolname
        FROM pg_class c CROSS JOIN LATERAL aclexplode(c.relacl) acl
        JOIN pg_roles r ON r.oid = acl.grantee
        WHERE c.oid = 'public.platform_admin_contact_disclosure_audit'::regclass
          AND acl.grantee <> c.relowner
    LOOP
        EXECUTE format('REVOKE ALL ON public.platform_admin_contact_disclosure_audit FROM %I', grant_entry.rolname);
    END LOOP;
    FOR grant_entry IN
        SELECT a.attname,
            CASE WHEN acl.grantee = 0 THEN 'PUBLIC' ELSE quote_ident(r.rolname) END AS grantee_sql
        FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid
        CROSS JOIN LATERAL aclexplode(a.attacl) acl
        LEFT JOIN pg_roles r ON r.oid = acl.grantee
        WHERE c.oid = 'public.platform_admin_contact_disclosure_audit'::regclass
          AND a.attnum > 0 AND NOT a.attisdropped AND acl.grantee <> c.relowner
    LOOP
        EXECUTE format('REVOKE ALL (%I) ON public.platform_admin_contact_disclosure_audit FROM %s', grant_entry.attname, grant_entry.grantee_sql);
    END LOOP;
    -- The disclosure writer reuses the restricted audit connection and may only
    -- append. The reader role gets nothing: evidence is not a browser read model.
    EXECUTE format('GRANT INSERT ON public.platform_admin_contact_disclosure_audit TO %I', audit_role);
END $mig$;
ALTER TABLE public.platform_admin_audit
    DROP CONSTRAINT platform_admin_audit_route_check,
    ADD CONSTRAINT platform_admin_audit_route_check
        CHECK (route IN ('authoring-settings', 'credit-commands', 'credit-summary', 'dashboard', 'overview', 'users', 'revenue', 'merchants', 'audit-security',
                         'analytics-web', 'analytics-studio', 'analytics-realtime', 'analytics-geography', 'data-quality',
                         'feedback-summary', 'feedback-list', 'survey-contacts', 'me', 'logout', 'fx', 'contacts-reveal', 'unknown'));
