-- 1. Access log of the new administrator routes: the 000082 list plus 'live-sessions' (list unfinished sessions),
--    'session-commands' (force-end a stuck session) and 'password-commands' (change the operator password).
-- 2. The operator login password can be changed from the administrator page. The bcrypt hash lives in ONE row; while the row
--    is absent the service keeps using LIVENTO_PLATFORM_ADMIN_LOGIN_PASSWORD_BCRYPT, so deleting the row is the rollback.
--    A restricted group role (provisioned with a LOGIN member like the avatar role) may read, insert and update that row only.
SET LOCAL lock_timeout = '5s';

ALTER TABLE public.platform_admin_audit
    DROP CONSTRAINT platform_admin_audit_route_check,
    ADD CONSTRAINT platform_admin_audit_route_check CHECK (route IN ('authoring-settings', 'credit-commands', 'credit-summary', 'dashboard','overview','users','revenue','merchants','audit-security','analytics-web','analytics-studio','analytics-realtime','analytics-geography','data-quality','feedback-summary','feedback-list','survey-contacts','me','logout','fx','contacts-reveal','customer-detail','customer-profile','customer-state','support-list','support-detail','support-history','support-summary','support-command','operations-communications','revenue-orders','costs-sessions','avatars','avatar-commands','live-sessions','session-commands','password-commands','unknown'));

CREATE TABLE IF NOT EXISTS public.platform_admin_login_credential (
    id              smallint    PRIMARY KEY CHECK (id = 1),
    password_bcrypt text        NOT NULL CHECK (password_bcrypt ~ '^\$2[aby]\$[0-9]{2}\$[./A-Za-z0-9]{53}$'),
    version         bigint      NOT NULL CHECK (version >= 1),
    updated_by      text        NOT NULL CHECK (updated_by ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'),
    updated_at      timestamptz NOT NULL DEFAULT now()
);
REVOKE ALL ON public.platform_admin_login_credential FROM PUBLIC;

DO $role$
DECLARE credential_role text := 'platform_admin_credentials_' || left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16);
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = credential_role) THEN
        EXECUTE format('CREATE ROLE %I NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS', credential_role);
    END IF;
    EXECUTE format('GRANT USAGE ON SCHEMA public TO %I', credential_role);
    EXECUTE format('GRANT SELECT, INSERT, UPDATE ON public.platform_admin_login_credential TO %I', credential_role);
END $role$;
