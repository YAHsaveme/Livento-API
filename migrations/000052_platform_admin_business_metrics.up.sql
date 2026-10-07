-- P0-FB-028b: restricted aggregate projections only; no provider/business write.
SET LOCAL lock_timeout = '5s';
DO $mig$
DECLARE
    suffix text := left(encode(sha256(convert_to(current_database(), 'UTF8')), 'hex'), 16);
    owner_role text := 'platform_admin_view_' || suffix;
    reader_role text := 'platform_admin_read_' || suffix;
    migrator text := current_user;
    view_name text;
BEGIN
    EXECUTE format('GRANT %I TO %I WITH SET TRUE', owner_role, migrator);
    EXECUTE format('GRANT SELECT (id, created_at) ON public.tenants TO %I', owner_role);
    EXECUTE format('GRANT SELECT (tenant_id, platform, created_at) ON public.platform_connections TO %I', owner_role);
    EXECUTE format('GRANT SELECT (platform) ON public.stream_sessions TO %I', owner_role);
    EXECUTE format('GRANT SELECT (generation, media_evidence_id) ON public.p0_media_sessions TO %I', owner_role);
    EXECUTE format('GRANT SELECT (first_ai_broadcast) ON public.ai_runtime_terminal_outcomes TO %I', owner_role);
    EXECUTE format('GRANT SELECT (tenant_id) ON public.live_credit_ledger_entries TO %I', owner_role);
    EXECUTE format('CREATE POLICY platform_admin_business_select ON public.platform_connections FOR SELECT TO %I USING (true)', owner_role);

    -- Cohort = workspace creation; stages are distinct recorded workspaces,
    -- never connections/sessions counted as additional merchants. A second
    -- business session is distinct from another execution of the same session.
    CREATE VIEW public.platform_admin_business_cohorts_v1 WITH (security_barrier = true) AS
    WITH connections AS (
        SELECT p.tenant_id, min(p.created_at) AS facebook_at
        FROM public.platform_connections p JOIN public.tenants t ON t.id=p.tenant_id
        WHERE p.platform='facebook' AND p.created_at >= t.created_at GROUP BY p.tenant_id
    ), session_stages AS (
        SELECT s.tenant_id, min(s.created_at) AS session_at
        FROM public.stream_sessions s JOIN connections c ON c.tenant_id=s.tenant_id
        WHERE s.platform='facebook' AND s.created_at >= c.facebook_at GROUP BY s.tenant_id
    ), live_sessions AS (
        SELECT m.tenant_id, m.stream_session_id, min(m.first_broadcast_at) AS first_at
        FROM public.p0_media_sessions m
        JOIN public.stream_sessions s ON s.tenant_id=m.tenant_id AND s.id=m.stream_session_id
        JOIN session_stages ss ON ss.tenant_id=s.tenant_id
        WHERE s.platform='facebook' AND s.created_at >= ss.session_at AND m.first_broadcast_at >= s.created_at AND m.media_evidence_id IS NOT NULL
        GROUP BY m.tenant_id, m.stream_session_id
    ), ordered AS (
        SELECT tenant_id, first_at, row_number() OVER (PARTITION BY tenant_id ORDER BY first_at, stream_session_id) AS n
        FROM live_sessions
    )
    SELECT t.id AS merchant_id, t.created_at AS cohort_at,
        c.facebook_at, ss.session_at,
        min(l.first_at) FILTER (WHERE l.n=1) AS first_live_at,
        min(l.first_at) FILTER (WHERE l.n=2) AS second_live_at,
        (SELECT min(terminal.terminal_at) FROM public.ai_runtime_terminal_outcomes terminal
            JOIN public.stream_sessions session ON session.tenant_id=terminal.tenant_id AND session.id=terminal.stream_session_id
            LEFT JOIN public.p0_media_sessions media ON media.tenant_id=terminal.tenant_id
                AND media.stream_session_id=terminal.stream_session_id AND media.generation=terminal.generation
            WHERE terminal.tenant_id=t.id AND terminal.first_ai_broadcast AND session.platform='facebook'
                AND session.created_at >= ss.session_at AND (media.first_broadcast_at IS NULL OR media.media_evidence_id IS NULL
                    OR media.first_broadcast_at < session.created_at OR media.first_broadcast_at > terminal.terminal_at)) AS unmeasured_live_at
    FROM public.tenants t LEFT JOIN connections c ON c.tenant_id=t.id
    LEFT JOIN session_stages ss ON ss.tenant_id=t.id LEFT JOIN ordered l ON l.tenant_id=t.id
    GROUP BY t.id, t.created_at, c.facebook_at, ss.session_at;

    -- Durations join the EXACT execution generation, never current/nearest
    -- media rows. Missing/invalid timestamps remain NULL, not zero duration.
    CREATE VIEW public.platform_admin_business_lives_v1 WITH (security_barrier = true) AS
    SELECT t.terminal_at AS observed_at, t.business_outcome AS outcome,
        CASE WHEN t.reason_code IN ('normal_end','merchant_emergency_end','entitlement_exhausted','pre_live_cancel','execution_failed')
             THEN t.reason_code ELSE 'redacted_other' END AS reason,
        (t.source='api_supervisor') AS supervisor, t.first_ai_broadcast AS reached_live,
        CASE WHEN t.first_ai_broadcast AND m.media_evidence_id IS NOT NULL AND m.first_broadcast_at IS NOT NULL AND m.first_broadcast_at <= t.terminal_at
             THEN extract(epoch FROM t.terminal_at-m.first_broadcast_at)::double precision * 1000 ELSE NULL END AS duration_ms,
        count(*)::bigint AS samples
    FROM public.ai_runtime_terminal_outcomes t LEFT JOIN public.p0_media_sessions m
        ON m.tenant_id=t.tenant_id AND m.stream_session_id=t.stream_session_id AND m.generation=t.generation
    GROUP BY t.terminal_at, t.business_outcome,
        CASE WHEN t.reason_code IN ('normal_end','merchant_emergency_end','entitlement_exhausted','pre_live_cancel','execution_failed')
             THEN t.reason_code ELSE 'redacted_other' END,
        (t.source='api_supervisor'), t.first_ai_broadcast,
        CASE WHEN t.first_ai_broadcast AND m.media_evidence_id IS NOT NULL AND m.first_broadcast_at IS NOT NULL AND m.first_broadcast_at <= t.terminal_at
             THEN extract(epoch FROM t.terminal_at-m.first_broadcast_at)::double precision * 1000 ELSE NULL END;

    CREATE VIEW public.platform_admin_business_credits_v1 WITH (security_barrier = true) AS
    SELECT tenant_id AS merchant_id, created_at AS observed_at, entry_kind, direction,
           sum(amount_ms)::double precision / 60000 AS minutes, count(*)::bigint AS samples
    FROM public.live_credit_ledger_entries GROUP BY tenant_id, created_at, entry_kind, direction;

    EXECUTE format('GRANT CREATE ON SCHEMA public TO %I', owner_role);
    FOREACH view_name IN ARRAY ARRAY['platform_admin_business_cohorts_v1','platform_admin_business_lives_v1','platform_admin_business_credits_v1'] LOOP
        EXECUTE format('ALTER VIEW public.%I OWNER TO %I', view_name, owner_role);
        EXECUTE format('SET ROLE %I', owner_role);
        EXECUTE format('REVOKE ALL ON public.%I FROM PUBLIC', view_name);
        EXECUTE format('GRANT SELECT ON public.%I TO %I', view_name, reader_role);
        RESET ROLE;
    END LOOP;
    EXECUTE format('REVOKE CREATE ON SCHEMA public FROM %I', owner_role);
    EXECUTE format('REVOKE %I FROM %I', owner_role, migrator);
END $mig$;
