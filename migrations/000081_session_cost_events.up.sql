-- M7.3: measured cost evidence per live session (LLM, TTS, AVATAR, LIVEKIT). Additive only: a new table, one
-- read-model view and one audit route. No existing table, column, row or policy changes.
--
-- The table stores MEASURED QUANTITIES reported by the Runtime (tokens, characters, audio milliseconds, seconds),
-- never money: prices live in the operator rate card and are applied when an administrator reads, so a price change
-- recomputes history and a missing price stays "unknown" instead of becoming a stored zero.
--
-- It is written only by ai-connector-service, through one INSERT ... SELECT that proves the full execution identity
-- (tenant, business session, runtime session, generation) against stream_sessions and ai_runtime_sessions.
SET LOCAL lock_timeout = '5s';

CREATE TABLE session_cost_events (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    stream_session_id UUID NOT NULL REFERENCES stream_sessions(id) ON DELETE CASCADE,
    -- Both are part of the proven execution identity and are never optional.
    runtime_session_id VARCHAR(255) NOT NULL,
    generation VARCHAR(255) NOT NULL,
    event_id VARCHAR(255) NOT NULL,
    cost_kind VARCHAR(8) NOT NULL,
    -- Idempotency unit chosen by the producer: one LLM call, one TTS phrase attempt, one avatar slice, one window.
    cost_key VARCHAR(255) NOT NULL,
    provider VARCHAR(60) NOT NULL DEFAULT '',
    model VARCHAR(120) NOT NULL DEFAULT '',
    -- 'unknown' = the provider reported no usage; the quantity columns are then NULL (never 0).
    usage_source VARCHAR(12) NOT NULL,
    input_tokens BIGINT,
    output_tokens BIGINT,
    characters BIGINT,
    audio_ms BIGINT,
    seconds NUMERIC(12,3),
    occurred_at TIMESTAMPTZ NOT NULL,
    -- sha256 of the canonical cost fields: the same semantic key with other content is a conflict, not a replay.
    content_hash CHAR(64) NOT NULL,
    received_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT session_cost_events_event_unique UNIQUE (tenant_id, event_id),
    CONSTRAINT session_cost_events_semantic_unique UNIQUE (tenant_id, stream_session_id, runtime_session_id, generation, cost_kind, cost_key),
    CONSTRAINT session_cost_events_kind_check CHECK (cost_kind IN ('LLM', 'TTS', 'AVATAR', 'LIVEKIT')),
    CONSTRAINT session_cost_events_source_check CHECK (usage_source IN ('provider', 'measured', 'derived', 'unknown')),
    CONSTRAINT session_cost_events_identity_check CHECK (char_length(btrim(runtime_session_id)) > 0 AND char_length(btrim(generation)) > 0
        AND char_length(btrim(event_id)) > 0 AND char_length(btrim(cost_key)) > 0),
    CONSTRAINT session_cost_events_hash_check CHECK (content_hash ~ '^[0-9a-f]{64}$'),
    CONSTRAINT session_cost_events_nonneg_check CHECK (coalesce(input_tokens, 0) >= 0 AND coalesce(output_tokens, 0) >= 0
        AND coalesce(characters, 0) >= 0 AND coalesce(audio_ms, 0) >= 0 AND coalesce(seconds, 0) >= 0),
    -- Token counts exist only for LLM, come in pairs, and only a provider can vouch for them.
    CONSTRAINT session_cost_events_llm_tokens_check CHECK (
        (cost_kind = 'LLM' AND ((input_tokens IS NULL AND output_tokens IS NULL AND usage_source = 'unknown')
                             OR (input_tokens IS NOT NULL AND output_tokens IS NOT NULL AND usage_source = 'provider')))
        OR (cost_kind <> 'LLM' AND input_tokens IS NULL AND output_tokens IS NULL AND usage_source <> 'unknown')),
    CONSTRAINT session_cost_events_tts_check CHECK (cost_kind <> 'TTS' OR characters IS NOT NULL OR audio_ms IS NOT NULL),
    CONSTRAINT session_cost_events_tts_only_check CHECK (cost_kind = 'TTS' OR (characters IS NULL AND audio_ms IS NULL)),
    CONSTRAINT session_cost_events_seconds_check CHECK ((cost_kind IN ('AVATAR', 'LIVEKIT')) = (seconds IS NOT NULL))
);

CREATE INDEX idx_session_cost_events_session ON session_cost_events (tenant_id, stream_session_id, cost_kind);
CREATE INDEX idx_session_cost_events_occurred ON session_cost_events (occurred_at);

-- The admin cost list pages sessions by start time across all tenants; without this it scans stream_sessions.
CREATE INDEX idx_stream_sessions_actual_start ON stream_sessions (actual_start_at DESC, id DESC) WHERE actual_start_at IS NOT NULL;

ALTER TABLE session_cost_events ENABLE ROW LEVEL SECURITY;

-- Same convention as payment_orders (000018) and email_outbox (000059): ENABLE only, not FORCE. Isolation does
-- NOT depend on this policy: every query filters by tenant_id explicitly. The policy exists so a tenant-scoped
-- role sees only its own rows.
CREATE POLICY session_cost_events_tenant_isolation ON session_cost_events
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

REVOKE ALL ON session_cost_events FROM PUBLIC;

-- Administrator read model, same pattern as 000051/000075: roles come from 51; the non-login view owner alone reads
-- the sources through column grants and SELECT-only policies; the reader role sees only the view.
DO $mig$
DECLARE
    suffix text := left(encode(sha256(convert_to(current_database(), 'UTF8')), 'hex'), 16);
    owner_role text := 'platform_admin_view_' || suffix;
    reader_role text := 'platform_admin_read_' || suffix;
    migrator text := current_user;
    acl_role text;
BEGIN
    IF (SELECT count(*) FROM pg_roles WHERE rolname IN (owner_role, reader_role)
        AND NOT (rolcanlogin OR rolsuper OR rolbypassrls OR rolcreaterole OR rolcreatedb OR rolreplication)) <> 2 THEN
        RAISE EXCEPTION 'missing or unsafe platform admin roles';
    END IF;
    EXECUTE format('GRANT %I TO %I WITH SET TRUE', owner_role, migrator);
    -- Quantities only: no event id, cost key, content hash or runtime/generation identifiers.
    EXECUTE format('GRANT SELECT (tenant_id, stream_session_id, cost_kind, provider, model, usage_source, input_tokens, output_tokens, characters, audio_ms, seconds, occurred_at) ON public.session_cost_events TO %I', owner_role);
    EXECUTE format('CREATE POLICY platform_admin_session_costs_select ON public.session_cost_events FOR SELECT TO %I USING (true)', owner_role);
    -- Live duration of the session (the SELECT policy on stream_sessions already exists since 51).
    EXECUTE format('GRANT SELECT (actual_start_at, actual_end_at) ON public.stream_sessions TO %I', owner_role);

    EXECUTE format('GRANT CREATE ON SCHEMA public TO %I', owner_role);
    EXECUTE format('SET ROLE %I', owner_role);
    -- A started session appears once per cost event, or once with NULL cost columns when nothing was measured.
    CREATE VIEW public.platform_admin_session_costs_v1
        (tenant_id, stream_session_id, session_started_at, session_ended_at, cost_kind, provider, model, usage_source,
         input_tokens, output_tokens, characters, audio_ms, seconds, occurred_at) WITH (security_barrier = true) AS
    SELECT s.tenant_id, s.id, s.actual_start_at, s.actual_end_at, e.cost_kind, e.provider, e.model, e.usage_source,
        e.input_tokens, e.output_tokens, e.characters, e.audio_ms, e.seconds, e.occurred_at
    FROM public.stream_sessions s
    LEFT JOIN public.session_cost_events e ON e.tenant_id = s.tenant_id AND e.stream_session_id = s.id
    WHERE s.actual_start_at IS NOT NULL;
    COMMENT ON VIEW public.platform_admin_session_costs_v1 IS
        'Measured cost quantities per started session. Quantities only, never money: NULL cost_kind means nothing was measured, NULL tokens mean the provider reported none. Prices come from the operator rate card.';

    EXECUTE 'REVOKE ALL ON public.platform_admin_session_costs_v1 FROM PUBLIC';
    -- Clear creator default/custom ACLs, then regrant only reader SELECT.
    FOR acl_role IN
        SELECT DISTINCT r.rolname
        FROM pg_class c CROSS JOIN LATERAL aclexplode(c.relacl) acl
        JOIN pg_roles r ON r.oid = acl.grantee
        WHERE c.oid = to_regclass('public.platform_admin_session_costs_v1')
            AND acl.grantee <> owner_role::regrole
    LOOP
        EXECUTE format('REVOKE ALL ON public.platform_admin_session_costs_v1 FROM %I', acl_role);
    END LOOP;
    EXECUTE format('GRANT SELECT ON public.platform_admin_session_costs_v1 TO %I', reader_role);
    EXECUTE format('SET ROLE %I', migrator);
    EXECUTE format('REVOKE CREATE ON SCHEMA public FROM %I', owner_role);
    EXECUTE format('REVOKE %I FROM %I', owner_role, migrator);
END $mig$;

-- Canonical audit route for GET /costs/sessions (31-day window, like every route outside the long-window list).
ALTER TABLE public.platform_admin_audit
    DROP CONSTRAINT platform_admin_audit_route_check,
    ADD CONSTRAINT platform_admin_audit_route_check CHECK (route IN ('authoring-settings', 'credit-commands', 'credit-summary', 'dashboard','overview','users','revenue','merchants','audit-security','analytics-web','analytics-studio','analytics-realtime','analytics-geography','data-quality','feedback-summary','feedback-list','survey-contacts','me','logout','fx','contacts-reveal','customer-detail','customer-profile','customer-state','support-list','support-detail','support-history','support-summary','support-command','operations-communications','revenue-orders','costs-sessions','unknown'));
