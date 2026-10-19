-- Canonical audit route for GET /revenue/orders (recent payment orders, newest first).
SET LOCAL lock_timeout = '5s';
ALTER TABLE public.platform_admin_audit
    DROP CONSTRAINT platform_admin_audit_check,
    ADD CONSTRAINT platform_admin_audit_check
        CHECK ((window_from IS NULL AND window_to IS NULL AND page_limit IS NULL AND page_offset IS NULL)
            OR (window_from IS NOT NULL AND window_to IS NOT NULL AND page_limit IS NOT NULL AND page_offset IS NOT NULL
                AND window_to > window_from
                AND window_to - window_from <= CASE
                    WHEN route IN ('overview', 'users', 'revenue', 'merchants', 'audit-security',
                                   'analytics-web', 'analytics-studio', 'analytics-geography', 'data-quality',
                                   'feedback-summary', 'feedback-list', 'survey-contacts', 'operations-communications', 'revenue-orders') THEN interval '366 days'
                    ELSE interval '31 days'
                END
                AND page_limit BETWEEN 1 AND 100 AND page_offset BETWEEN 0 AND 10000)),
    DROP CONSTRAINT platform_admin_audit_route_check,
    ADD CONSTRAINT platform_admin_audit_route_check CHECK (route IN ('authoring-settings', 'credit-commands', 'credit-summary', 'dashboard','overview','users','revenue','merchants','audit-security','analytics-web','analytics-studio','analytics-realtime','analytics-geography','data-quality','feedback-summary','feedback-list','survey-contacts','me','logout','fx','contacts-reveal','customer-detail','customer-profile','customer-state','support-list','support-detail','support-history','support-summary','support-command','operations-communications','revenue-orders','unknown'));
