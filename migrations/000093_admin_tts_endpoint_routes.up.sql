-- Access log of the TTS address administrator routes: the 000092 list plus 'tts-endpoint' (read the address) and
-- 'tts-commands' (change or clear it). Additive; no table, role or grant changes.
SET LOCAL lock_timeout = '5s';

ALTER TABLE public.platform_admin_audit
    DROP CONSTRAINT platform_admin_audit_route_check,
    ADD CONSTRAINT platform_admin_audit_route_check CHECK (route IN ('authoring-settings', 'credit-commands', 'credit-summary', 'dashboard','overview','users','revenue','merchants','audit-security','analytics-web','analytics-studio','analytics-realtime','analytics-geography','data-quality','feedback-summary','feedback-list','survey-contacts','me','logout','fx','contacts-reveal','customer-detail','customer-profile','customer-state','support-list','support-detail','support-history','support-summary','support-command','operations-communications','revenue-orders','costs-sessions','avatars','avatar-commands','live-sessions','session-commands','password-commands','tts-endpoint','tts-commands','unknown'));
