SET LOCAL lock_timeout = '5s';
-- golang-migrate marks a version dirty before it runs down SQL, so this migration must never refuse evidence: when audit rows
-- for the new routes exist the extended CHECK is kept (rerun 000093 up to be consistent); otherwise the 000092 list is restored.
DO $mig$
BEGIN
    IF EXISTS (SELECT 1 FROM public.platform_admin_audit WHERE route IN ('tts-endpoint', 'tts-commands')) THEN
        RAISE NOTICE 'tts route rollback preserved audit evidence and the extended route CHECK';
        RETURN;
    END IF;
    ALTER TABLE public.platform_admin_audit
        DROP CONSTRAINT platform_admin_audit_route_check,
        ADD CONSTRAINT platform_admin_audit_route_check CHECK (route IN ('authoring-settings', 'credit-commands', 'credit-summary', 'dashboard','overview','users','revenue','merchants','audit-security','analytics-web','analytics-studio','analytics-realtime','analytics-geography','data-quality','feedback-summary','feedback-list','survey-contacts','me','logout','fx','contacts-reveal','customer-detail','customer-profile','customer-state','support-list','support-detail','support-history','support-summary','support-command','operations-communications','revenue-orders','costs-sessions','avatars','avatar-commands','live-sessions','session-commands','password-commands','unknown'));
END $mig$;
