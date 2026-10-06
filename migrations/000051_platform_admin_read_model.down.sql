-- Audit history is intentionally preserved. An operator archives it explicitly.
-- Never erase audit records as a side effect of disabling/removing the dashboard.
DROP VIEW IF EXISTS platform_admin_events_v1, platform_admin_snapshot_v1, platform_admin_merchants_v1;
DO $mig$
DECLARE
    suffix text := left(encode(sha256(convert_to(current_database(), 'UTF8')), 'hex'), 16);
    tbl text;
BEGIN
    FOREACH tbl IN ARRAY ARRAY['stream_sessions', 'ai_runtime_sessions', 'ai_runtime_terminal_outcomes', 'session_egress_ledger', 'p0_media_sessions', 'stream_session_status_events', 'moderation_queue_events', 'live_credit_ledger_entries'] LOOP
        EXECUTE format('DROP POLICY IF EXISTS platform_admin_aggregate_select ON public.%I', tbl);
    END LOOP;
    -- NOLOGIN roles retained so externally managed runtime memberships are not
    -- silently dropped; reader now has no views. Audit insert remains append-only.
END $mig$;
