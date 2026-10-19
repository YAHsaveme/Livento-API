-- MVP M2: restricted per-execution live projection. The view owner already
-- holds the source column grants and SELECT policies (000051/000052); this
-- migration adds no source grant, policy or bypass.
SET LOCAL lock_timeout = '5s';
DO $mig$
DECLARE
    suffix text := left(encode(sha256(convert_to(current_database(), 'UTF8')), 'hex'), 16);
    owner_role text := 'platform_admin_view_' || suffix;
    reader_role text := 'platform_admin_read_' || suffix;
    migrator text := current_user;
BEGIN
    EXECUTE format('GRANT %I TO %I WITH SET TRUE', owner_role, migrator);

    -- One row per terminal execution, joined to the EXACT generation's media.
    -- outcome is the final business-session classification: an execution
    -- counts only when the session's final status agrees with its outcome;
    -- earlier generations and executions of non-final sessions are OPEN.
    -- On-air starts only at exact-generation media evidence inside the
    -- session/terminal bounds; otherwise NULL, never zero.
    CREATE VIEW public.platform_admin_business_executions_v1 WITH (security_barrier = true) AS
    SELECT t.tenant_id AS merchant_id, t.stream_session_id AS business_session_id, t.terminal_at AS observed_at,
        CASE WHEN EXISTS (
                 SELECT 1 FROM public.ai_runtime_terminal_outcomes newer
                 WHERE newer.tenant_id=t.tenant_id AND newer.stream_session_id=t.stream_session_id
                     AND newer.generation<>t.generation AND newer.terminal_at>=t.terminal_at
             ) THEN 'OPEN'
             WHEN s.status='ended' AND t.business_outcome='ENDED' THEN 'ENDED'
             WHEN s.status='failed' AND t.business_outcome='FAILED' THEN 'FAILED'
             WHEN s.status='canceled' AND t.business_outcome='CANCELED' THEN 'CANCELED'
             ELSE 'OPEN' END AS outcome,
        CASE WHEN t.reason_code IN ('normal_end','merchant_emergency_end','entitlement_exhausted','pre_live_cancel','execution_failed')
             THEN t.reason_code ELSE 'redacted_other' END AS reason,
        t.first_ai_broadcast AS reached_live,
        s.status IN ('ended','failed','canceled') AS session_final,
        CASE WHEN t.first_ai_broadcast AND m.media_evidence_id IS NOT NULL
                AND m.first_broadcast_at >= s.created_at AND m.first_broadcast_at <= t.terminal_at
             THEN m.first_broadcast_at ELSE NULL END AS on_air_started_at,
        CASE WHEN t.first_ai_broadcast AND m.media_evidence_id IS NOT NULL
                AND m.first_broadcast_at >= s.created_at AND m.first_broadcast_at <= t.terminal_at
             THEN extract(epoch FROM t.terminal_at-m.first_broadcast_at)::double precision * 1000 ELSE NULL END AS on_air_ms
    FROM public.ai_runtime_terminal_outcomes t
    JOIN public.stream_sessions s ON s.tenant_id=t.tenant_id AND s.id=t.stream_session_id
    LEFT JOIN public.p0_media_sessions m
        ON m.tenant_id=t.tenant_id AND m.stream_session_id=t.stream_session_id AND m.generation=t.generation;

    EXECUTE format('GRANT CREATE ON SCHEMA public TO %I', owner_role);
    EXECUTE format('ALTER VIEW public.%I OWNER TO %I', 'platform_admin_business_executions_v1', owner_role);
    EXECUTE format('SET ROLE %I', owner_role);
    EXECUTE format('REVOKE ALL ON public.%I FROM PUBLIC', 'platform_admin_business_executions_v1');
    EXECUTE format('GRANT SELECT ON public.%I TO %I', 'platform_admin_business_executions_v1', reader_role);
    RESET ROLE;
    EXECUTE format('REVOKE CREATE ON SCHEMA public FROM %I', owner_role);
    EXECUTE format('REVOKE %I FROM %I', owner_role, migrator);
END $mig$;
