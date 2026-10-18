SET LOCAL lock_timeout = '5s';
-- Disclosure evidence is never erased or rewritten by a downgrade: refuse while
-- any reveal was recorded. The route check restore likewise fails (and changes
-- nothing) while contacts-reveal audit rows exist.
DO $mig$
BEGIN
    IF to_regclass('public.platform_admin_contact_disclosure_audit') IS NOT NULL
       AND EXISTS (SELECT 1 FROM public.platform_admin_contact_disclosure_audit) THEN
        RAISE EXCEPTION 'platform admin contact disclosure evidence exists; downgrade refused';
    END IF;
END $mig$;
ALTER TABLE public.platform_admin_audit
    DROP CONSTRAINT platform_admin_audit_route_check,
    ADD CONSTRAINT platform_admin_audit_route_check
        CHECK (route IN ('authoring-settings', 'credit-commands', 'credit-summary', 'dashboard', 'overview', 'users', 'revenue', 'merchants', 'audit-security',
                         'analytics-web', 'analytics-studio', 'analytics-realtime', 'analytics-geography', 'data-quality',
                         'feedback-summary', 'feedback-list', 'survey-contacts', 'me', 'logout', 'fx', 'unknown'));
DROP TABLE IF EXISTS public.platform_admin_contact_disclosure_audit;
