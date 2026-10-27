SET LOCAL lock_timeout = '5s';
-- golang-migrate marks a version dirty before it runs down SQL, so this migration must never refuse evidence. A stored
-- password row or audit rows for the new routes are preserved (with the extended CHECK); the group role's grants are removed.
DO $mig$
DECLARE
    credential_role text := 'platform_admin_credentials_' || left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16);
    has_audit boolean := EXISTS (SELECT 1 FROM public.platform_admin_audit WHERE route IN ('live-sessions', 'session-commands', 'password-commands'));
    has_password boolean := false;
BEGIN
    IF to_regclass('public.platform_admin_login_credential') IS NOT NULL THEN
        SELECT EXISTS (SELECT 1 FROM public.platform_admin_login_credential) INTO has_password;
    END IF;
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = credential_role) AND to_regclass('public.platform_admin_login_credential') IS NOT NULL THEN
        EXECUTE format('REVOKE ALL ON public.platform_admin_login_credential FROM %I', credential_role);
    END IF;
    IF has_audit OR has_password THEN
        RAISE NOTICE 'admin route rollback preserved audit evidence / the stored password; rerun 000092 up to restore the grants';
        RETURN;
    END IF;
    DROP TABLE IF EXISTS public.platform_admin_login_credential;
    ALTER TABLE public.platform_admin_audit
        DROP CONSTRAINT platform_admin_audit_route_check,
        ADD CONSTRAINT platform_admin_audit_route_check CHECK (route IN ('authoring-settings', 'credit-commands', 'credit-summary', 'dashboard','overview','users','revenue','merchants','audit-security','analytics-web','analytics-studio','analytics-realtime','analytics-geography','data-quality','feedback-summary','feedback-list','survey-contacts','me','logout','fx','contacts-reveal','customer-detail','customer-profile','customer-state','support-list','support-detail','support-history','support-summary','support-command','operations-communications','revenue-orders','costs-sessions','avatars','avatar-commands','unknown'));
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = credential_role) THEN
        IF EXISTS (SELECT 1 FROM pg_auth_members m JOIN pg_roles r ON r.oid = m.roleid WHERE r.rolname = credential_role) THEN
            RAISE NOTICE 'admin credential rollback retained group role % because it still has members', credential_role;
        ELSE
            BEGIN
                EXECUTE format('REVOKE USAGE ON SCHEMA public FROM %I', credential_role);
                EXECUTE format('DROP ROLE %I', credential_role);
            EXCEPTION WHEN OTHERS THEN
                RAISE NOTICE 'admin credential rollback retained group role % : %', credential_role, SQLERRM;
            END;
        END IF;
    END IF;
END $mig$;
