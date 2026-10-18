SET LOCAL lock_timeout = '5s';
-- Durable, shared platform-administrator sessions. Every operator access token
-- carries a jti registered here; authentication fails closed unless the row is
-- active. No token bytes, secrets or credentials are stored: only the opaque
-- session id, operator subject and lifetime. Logout is the narrow state-write
-- exception and only sets revoked_at. Expired rows are deleted in bounded
-- batches by the service, so the table cannot grow without bound.
CREATE TABLE IF NOT EXISTS public.platform_admin_sessions (
    jti uuid PRIMARY KEY,
    subject_id uuid NOT NULL,
    issued_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL,
    revoked_at timestamptz,
    CONSTRAINT platform_admin_sessions_lifetime_check
        CHECK (expires_at > issued_at AND expires_at - issued_at <= interval '15 minutes')
);
CREATE INDEX IF NOT EXISTS platform_admin_sessions_expires_idx ON public.platform_admin_sessions (expires_at);
REVOKE ALL ON public.platform_admin_sessions FROM PUBLIC;
DO $mig$
DECLARE
    audit_role text := 'platform_admin_audit_' || left(encode(sha256(convert_to(current_database(), 'UTF8')), 'hex'), 16);
    grant_entry record;
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = audit_role AND NOT (rolcanlogin OR rolsuper OR rolbypassrls OR rolcreaterole OR rolcreatedb OR rolreplication)) THEN
        RAISE EXCEPTION 'missing or unsafe platform admin audit role';
    END IF;
    -- Creator default ACLs (and grants on an existing table during replay)
    -- must not disclose operator sessions to unrelated roles. Table revokes
    -- do not remove column grants, so clear both before granting the contract.
    FOR grant_entry IN
        SELECT DISTINCT r.rolname
        FROM pg_class c CROSS JOIN LATERAL aclexplode(c.relacl) acl
        JOIN pg_roles r ON r.oid = acl.grantee
        WHERE c.oid = 'public.platform_admin_sessions'::regclass
          AND acl.grantee <> c.relowner
    LOOP
        EXECUTE format('REVOKE ALL ON public.platform_admin_sessions FROM %I', grant_entry.rolname);
    END LOOP;
    FOR grant_entry IN
        SELECT a.attname,
            CASE WHEN acl.grantee = 0 THEN 'PUBLIC' ELSE quote_ident(r.rolname) END AS grantee_sql
        FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid
        CROSS JOIN LATERAL aclexplode(a.attacl) acl
        LEFT JOIN pg_roles r ON r.oid = acl.grantee
        WHERE c.oid = 'public.platform_admin_sessions'::regclass
          AND a.attnum > 0 AND NOT a.attisdropped AND acl.grantee <> c.relowner
    LOOP
        EXECUTE format('REVOKE ALL (%I) ON public.platform_admin_sessions FROM %s', grant_entry.attname, grant_entry.grantee_sql);
    END LOOP;
    -- The session writer reuses the restricted audit connection: it may read,
    -- register and delete session rows and update revoked_at only. The audit
    -- table itself stays INSERT-only and append-only.
    EXECUTE format('REVOKE ALL ON public.platform_admin_sessions FROM %I', audit_role);
    EXECUTE format('GRANT SELECT, INSERT, DELETE ON public.platform_admin_sessions TO %I', audit_role);
    EXECUTE format('GRANT UPDATE (revoked_at) ON public.platform_admin_sessions TO %I', audit_role);
END $mig$;
ALTER TABLE public.platform_admin_audit
    DROP CONSTRAINT platform_admin_audit_route_check,
    ADD CONSTRAINT platform_admin_audit_route_check
        CHECK (route IN ('authoring-settings', 'credit-commands', 'credit-summary', 'dashboard', 'overview', 'users', 'revenue', 'merchants', 'audit-security',
                         'analytics-web', 'analytics-studio', 'analytics-realtime', 'analytics-geography', 'data-quality',
                         'feedback-summary', 'feedback-list', 'survey-contacts', 'me', 'logout', 'fx', 'unknown'));
