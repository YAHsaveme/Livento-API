SET LOCAL lock_timeout = '5s';
-- Never refuses evidence (golang-migrate marks the version dirty before down SQL): when audit rows for the new routes or plan
-- history rows exist, the extended CHECK and the history table are kept (rerun 000102 up to be consistent).
DO $mig$
BEGIN
    IF EXISTS (SELECT 1 FROM public.platform_admin_audit WHERE route IN ('plans', 'plan-commands', 'tenant-wallets'))
       OR EXISTS (SELECT 1 FROM public.service_plan_history) THEN
        RAISE NOTICE 'plan management rollback preserved audit evidence, the history table and the extended route CHECK';
        RETURN;
    END IF;
    ALTER TABLE public.platform_admin_audit
        DROP CONSTRAINT platform_admin_audit_route_check,
        ADD CONSTRAINT platform_admin_audit_route_check CHECK (route IN ('authoring-settings', 'credit-commands', 'credit-summary', 'dashboard','overview','users','revenue','merchants','audit-security','analytics-web','analytics-studio','analytics-realtime','analytics-geography','data-quality','feedback-summary','feedback-list','survey-contacts','me','logout','fx','contacts-reveal','customer-detail','customer-profile','customer-state','support-list','support-detail','support-history','support-summary','support-command','operations-communications','revenue-orders','costs-sessions','avatars','avatar-commands','live-sessions','session-commands','password-commands','tts-endpoint','tts-commands','unknown'));
    DROP TABLE public.service_plan_history;
    DROP FUNCTION IF EXISTS service_plan_history_append_only();
    DROP FUNCTION IF EXISTS service_plan_in_use(text);
END $mig$;
