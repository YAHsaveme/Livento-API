SET LOCAL lock_timeout = '5s';
-- Fails (and changes nothing) while audit evidence for me/logout/fx exists:
-- audit history is never erased or rewritten by a downgrade.
ALTER TABLE public.platform_admin_audit
    DROP CONSTRAINT platform_admin_audit_route_check,
    ADD CONSTRAINT platform_admin_audit_route_check
        CHECK (route IN ('authoring-settings', 'credit-commands', 'credit-summary', 'dashboard', 'overview', 'users', 'revenue', 'merchants', 'audit-security',
                         'analytics-web', 'analytics-studio', 'analytics-realtime', 'analytics-geography', 'data-quality',
                         'feedback-summary', 'feedback-list', 'survey-contacts', 'unknown'));
-- Sessions are short-lived (<=15 minutes) authentication state, not evidence.
DROP TABLE IF EXISTS public.platform_admin_sessions;
