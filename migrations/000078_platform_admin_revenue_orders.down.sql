SET LOCAL lock_timeout = '5s';
-- Audit evidence is append-only: refuse (changing nothing) while any recent-orders read was recorded, since
-- the route check could not be restored without deleting evidence.
DO $mig$
BEGIN
    IF EXISTS (SELECT 1 FROM public.platform_admin_audit WHERE route = 'revenue-orders') THEN
        RAISE EXCEPTION 'platform admin revenue-orders audit evidence exists; downgrade refused';
    END IF;
END $mig$;
ALTER TABLE public.platform_admin_audit
    DROP CONSTRAINT platform_admin_audit_check,
    ADD CONSTRAINT platform_admin_audit_check
        CHECK ((window_from IS NULL AND window_to IS NULL AND page_limit IS NULL AND page_offset IS NULL)
            OR (window_from IS NOT NULL AND window_to IS NOT NULL AND page_limit IS NOT NULL AND page_offset IS NOT NULL
                AND window_to > window_from
                AND window_to - window_from <= CASE
                    WHEN route IN ('overview', 'users', 'revenue', 'merchants', 'audit-security',
                                   'analytics-web', 'analytics-studio', 'analytics-geography', 'data-quality',
                                   'feedback-summary', 'feedback-list', 'survey-contacts', 'operations-communications') THEN interval '366 days'
                    ELSE interval '31 days'
                END
                AND page_limit BETWEEN 1 AND 100 AND page_offset BETWEEN 0 AND 10000)),
    DROP CONSTRAINT platform_admin_audit_route_check,
    ADD CONSTRAINT platform_admin_audit_route_check CHECK (route IN ('authoring-settings', 'credit-commands', 'credit-summary', 'dashboard','overview','users','revenue','merchants','audit-security','analytics-web','analytics-studio','analytics-realtime','analytics-geography','data-quality','feedback-summary','feedback-list','survey-contacts','me','logout','fx','contacts-reveal','customer-detail','customer-profile','customer-state','support-list','support-detail','support-history','support-summary','support-command','operations-communications','unknown'));
