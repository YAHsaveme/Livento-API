-- P0-FB-028. No login role, credential, provider operation or background work is
-- enabled here. The operator grants runtime logins only the two NOLOGIN roles.
SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS platform_admin_audit (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    subject_id VARCHAR(128),
    route VARCHAR(64) NOT NULL CHECK (route IN ('dashboard', 'unknown')),
    outcome VARCHAR(24) NOT NULL CHECK (outcome IN ('allowed', 'denied', 'invalid_request', 'rate_limited', 'unavailable', 'denied_summary')),
    event_count INTEGER NOT NULL DEFAULT 1 CHECK (event_count BETWEEN 1 AND 1000000000),
    window_from TIMESTAMPTZ,
    window_to TIMESTAMPTZ,
    page_limit INTEGER,
    page_offset INTEGER,
    recorded_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CHECK ((window_from IS NULL AND window_to IS NULL AND page_limit IS NULL AND page_offset IS NULL)
        OR (window_to > window_from AND window_to - window_from <= interval '31 days'
            AND page_limit BETWEEN 1 AND 100 AND page_offset BETWEEN 0 AND 10000))
);
CREATE OR REPLACE FUNCTION platform_admin_audit_append_only() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog, pg_temp AS $$
BEGIN RAISE EXCEPTION 'platform admin audit is append-only'; END; $$;
REVOKE ALL ON FUNCTION platform_admin_audit_append_only() FROM PUBLIC;
DROP TRIGGER IF EXISTS platform_admin_audit_no_edit ON platform_admin_audit;
DROP TRIGGER IF EXISTS platform_admin_audit_no_truncate ON platform_admin_audit;
CREATE TRIGGER platform_admin_audit_no_edit BEFORE UPDATE OR DELETE ON platform_admin_audit
FOR EACH ROW EXECUTE FUNCTION platform_admin_audit_append_only();
CREATE TRIGGER platform_admin_audit_no_truncate BEFORE TRUNCATE ON platform_admin_audit
FOR EACH STATEMENT EXECUTE FUNCTION platform_admin_audit_append_only();
REVOKE ALL ON platform_admin_audit FROM PUBLIC;

-- The view owner is not a service login and does not own the source tables.
-- Explicit SELECT-only policies work even on FORCE ROW LEVEL SECURITY tables;
-- no BYPASSRLS, superuser or settable-GUC bypass is used.
DO $mig$
DECLARE
    suffix text := left(encode(sha256(convert_to(current_database(), 'UTF8')), 'hex'), 16);
    owner_role text := 'platform_admin_view_' || suffix;
    reader_role text := 'platform_admin_read_' || suffix;
    audit_role text := 'platform_admin_audit_' || suffix;
    migrator text := current_user;
    tbl text;
BEGIN
    FOREACH tbl IN ARRAY ARRAY[owner_role, reader_role, audit_role] LOOP
        IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = tbl) THEN
            EXECUTE format('CREATE ROLE %I NOLOGIN NOSUPERUSER NOBYPASSRLS NOINHERIT', tbl);
        ELSIF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = tbl AND (rolcanlogin OR rolsuper OR rolbypassrls OR rolcreaterole OR rolcreatedb)) THEN
            RAISE EXCEPTION 'unsafe retained platform admin role';
        END IF;
    END LOOP;
    EXECUTE format('GRANT %I TO %I WITH SET TRUE', owner_role, migrator);
    EXECUTE format('GRANT USAGE ON SCHEMA public TO %I, %I, %I', owner_role, reader_role, audit_role);
    EXECUTE format('GRANT SELECT (id, tenant_id, status, created_at) ON public.stream_sessions TO %I', owner_role);
    EXECUTE format('GRANT SELECT (tenant_id, stream_session_id, runtime_session_id, generation, terminal_phase, reason_code, failure_class, business_outcome, source, terminal_at) ON public.ai_runtime_terminal_outcomes TO %I', owner_role);
    EXECUTE format('GRANT SELECT (tenant_id, stream_session_id, runtime_session_id, metadata) ON public.ai_runtime_sessions TO %I', owner_role);
    EXECUTE format('GRANT SELECT (tenant_id, stream_session_id, state) ON public.session_egress_ledger TO %I', owner_role);
    EXECUTE format('GRANT SELECT (tenant_id, stream_session_id, first_broadcast_at) ON public.p0_media_sessions TO %I', owner_role);
    EXECUTE format('GRANT SELECT (tenant_id, session_id, to_status, occurred_at) ON public.stream_session_status_events TO %I', owner_role);
    EXECUTE format('GRANT SELECT (item_id, event_type, to_status, metadata, occurred_at) ON public.moderation_queue_events TO %I', owner_role);
    EXECUTE format('GRANT SELECT (entry_kind, direction, amount_ms, reason_code, created_at) ON public.live_credit_ledger_entries TO %I', owner_role);
    FOREACH tbl IN ARRAY ARRAY['stream_sessions', 'ai_runtime_sessions', 'ai_runtime_terminal_outcomes', 'session_egress_ledger', 'p0_media_sessions', 'stream_session_status_events', 'moderation_queue_events', 'live_credit_ledger_entries'] LOOP
        EXECUTE format('CREATE POLICY platform_admin_aggregate_select ON public.%I FOR SELECT TO %I USING (true)', tbl, owner_role);
    END LOOP;

    CREATE VIEW public.platform_admin_events_v1 WITH (security_barrier = true) AS
    SELECT terminal_at AS observed_at, v.metric_id, sum(v.value)::double precision AS value, sum(v.samples)::bigint AS samples
    FROM public.ai_runtime_terminal_outcomes t
    CROSS JOIN LATERAL (VALUES
        ('terminal_ended', (t.business_outcome = 'ENDED')::integer::double precision, 1::bigint),
        ('terminal_failed', (t.terminal_phase = 'failed')::integer::double precision, 1::bigint),
        ('control_lost', coalesce((t.failure_class = 'control_lost')::integer, 0)::double precision, 1::bigint),
        ('runtime_lost', coalesce((t.failure_class = 'runtime_lost')::integer, 0)::double precision, 1::bigint),
        ('supervisor_interventions', (t.source = 'api_supervisor')::integer::double precision, 1::bigint),
        ('terminal_reason_' || CASE WHEN t.reason_code IN ('normal_end', 'merchant_emergency_end', 'entitlement_exhausted', 'pre_live_cancel', 'execution_failed') THEN t.reason_code ELSE 'redacted_other' END, 1::double precision, 1::bigint),
        ('terminal_failure_' || CASE WHEN t.failure_class IN ('runtime_lost', 'runtime_error', 'platform_failed', 'media_failed', 'cleanup_failed', 'safety_failed', 'control_lost') THEN t.failure_class ELSE 'none' END, 1::double precision, 1::bigint)
    ) v(metric_id, value, samples)
    GROUP BY terminal_at, v.metric_id
    UNION ALL
    SELECT created_at, 'live_credit_minutes_used', sum(CASE WHEN direction = 'debit' THEN amount_ms ELSE -amount_ms END)::double precision / 60000, count(*)
    FROM public.live_credit_ledger_entries WHERE entry_kind IN ('usage', 'adjustment') GROUP BY created_at
    UNION ALL
    SELECT created_at, 'live_credit_adjustments', count(*)::double precision, count(*)
    FROM public.live_credit_ledger_entries WHERE entry_kind = 'adjustment' GROUP BY created_at
    UNION ALL
    SELECT created_at, 'adjustment_reason_' || CASE WHEN reason_code IN ('late_evidence_correction', 'media_evidence_mismatch', 'missing_corroboration', 'end_not_after_start', 'unbilled_missing_evidence') THEN reason_code ELSE 'redacted_other' END,
           count(*)::double precision, count(*)
    FROM public.live_credit_ledger_entries WHERE entry_kind = 'adjustment'
    GROUP BY created_at, CASE WHEN reason_code IN ('late_evidence_correction', 'media_evidence_mismatch', 'missing_corroboration', 'end_not_after_start', 'unbilled_missing_evidence') THEN reason_code ELSE 'redacted_other' END
    UNION ALL
    -- Manual decisions, plus automatic terminal outcomes the chat gate persists as
    -- 'created' events (automated=true). Pending creations are never counted, and an
    -- automatic outcome is skipped when the same item later has a decision event.
    SELECT occurred_at, 'moderation_' || to_status, count(*)::double precision, count(*)
    FROM public.moderation_queue_events e
    WHERE to_status IN ('blocked', 'approved', 'rejected') AND (
        event_type = 'decision' OR (
            event_type = 'created' AND metadata->>'automated' = 'true' AND NOT EXISTS (
                SELECT 1 FROM public.moderation_queue_events d
                WHERE d.item_id = e.item_id AND d.event_type = 'decision' AND d.to_status IN ('blocked', 'approved', 'rejected')))
    )
    GROUP BY occurred_at, to_status;

    CREATE VIEW public.platform_admin_snapshot_v1 WITH (security_barrier = true) AS
    SELECT 'live_sessions_now'::text AS metric_id, count(*)::double precision AS value
    FROM public.stream_sessions WHERE status = 'live'
    UNION ALL
    SELECT 'business_terminal_divergence', count(*)::double precision
    FROM public.stream_sessions s
    JOIN public.ai_runtime_sessions r ON r.tenant_id = s.tenant_id AND r.stream_session_id = s.id
    JOIN public.ai_runtime_terminal_outcomes t ON t.tenant_id = s.tenant_id AND t.stream_session_id = s.id
        AND t.generation = r.metadata->>'execution_generation' AND t.runtime_session_id = r.runtime_session_id
    WHERE s.status <> lower(t.business_outcome)
    UNION ALL
    SELECT 'orphan_egress_count', count(*)::double precision
    FROM public.session_egress_ledger l JOIN public.stream_sessions s ON s.tenant_id = l.tenant_id AND s.id = l.stream_session_id
    WHERE l.state <> 'stopped' AND s.status IN ('ended', 'failed', 'canceled');

    CREATE VIEW public.platform_admin_merchants_v1 WITH (security_barrier = true) AS
    SELECT tenant_id AS merchant_id, created_at AS observed_at, count(*)::bigint AS sessions
    FROM public.stream_sessions GROUP BY tenant_id, created_at;

    EXECUTE format('GRANT CREATE ON SCHEMA public TO %I', owner_role);
    FOREACH tbl IN ARRAY ARRAY['platform_admin_events_v1', 'platform_admin_snapshot_v1', 'platform_admin_merchants_v1'] LOOP
        EXECUTE format('ALTER VIEW public.%I OWNER TO %I', tbl, owner_role);
        EXECUTE format('SET ROLE %I', owner_role);
        EXECUTE format('REVOKE ALL ON public.%I FROM PUBLIC', tbl);
        EXECUTE format('GRANT SELECT ON public.%I TO %I', tbl, reader_role);
        RESET ROLE;
    END LOOP;
    EXECUTE format('REVOKE CREATE ON SCHEMA public FROM %I', owner_role);
    EXECUTE format('REVOKE %I FROM %I', owner_role, migrator);
    EXECUTE format('GRANT INSERT ON public.platform_admin_audit TO %I', audit_role);
END $mig$;
