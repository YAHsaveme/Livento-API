-- P0-FB-010 D5: durable, server-owned media join state for Facebook P0
-- sessions (avatar -> LiveKit room -> egress -> Facebook ingest), plus the
-- read-only media evidence projection consumed by usage (D3).
-- Number 000046 is provisional: it is renumbered at merge (Lanes 2.5).
-- Self-contained: depends only on tenants, stream_sessions and set_updated_at().

CREATE TABLE p0_media_sessions (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    stream_session_id UUID NOT NULL,
    runtime_session_id TEXT NOT NULL,
    generation TEXT NOT NULL,
    state TEXT NOT NULL DEFAULT 'pending',
    binding_id UUID,
    destination_id UUID,
    external_live_id TEXT,
    room_name TEXT,
    avatar_identity TEXT,
    source_id TEXT,
    egress_id TEXT,
    readiness_id TEXT,
    readiness_recorded_at TIMESTAMPTZ,
    publish_requested_at TIMESTAMPTZ,
    live_confirmed_at TIMESTAMPTZ,
    opening_turn_id TEXT,
    media_utterance_id TEXT,
    media_evidence_id TEXT,
    first_broadcast_at TIMESTAMPTZ,
    -- F3: last positive observation per source. An interval only exists when a failure was
    -- observed, so a stale value here means "unknown", never "healthy" (C-USAGE-EVIDENCE-001).
    media_last_ok_at TIMESTAMPTZ,
    platform_last_ok_at TIMESTAMPTZ,
    cleanup JSONB NOT NULL DEFAULT '{"status":"pending","attempts":0,"last_error_class":"","refs":{"media":"","livekit_room":"","egress":"","platform_live":""}}'::jsonb,
    last_error_class TEXT NOT NULL DEFAULT '',
    lease_until TIMESTAMPTZ,
    -- Generated at every claim and required by every save: a worker whose lease expired and whose row
    -- was claimed by another worker can no longer overwrite it or clear the new lease.
    claim_token UUID,
    state_entered_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT p0_media_sessions_stream_fk
        FOREIGN KEY (tenant_id, stream_session_id)
        REFERENCES stream_sessions (tenant_id, id) ON DELETE CASCADE,
    CONSTRAINT p0_media_sessions_identity_unique UNIQUE (tenant_id, stream_session_id, generation),
    CONSTRAINT p0_media_sessions_media_evidence_unique UNIQUE (media_evidence_id),
    CONSTRAINT p0_media_sessions_state_check CHECK (state IN (
        'pending', 'avatar_wait', 'egress_starting', 'ingest_check', 'readiness_submitted',
        'ready', 'published', 'broadcast_evidenced', 'cleaning', 'cleaned', 'failed')),
    CONSTRAINT p0_media_sessions_evidence_complete_check CHECK (
        media_evidence_id IS NULL
        OR (first_broadcast_at IS NOT NULL AND opening_turn_id IS NOT NULL
            AND media_utterance_id IS NOT NULL AND egress_id IS NOT NULL)),
    CONSTRAINT p0_media_sessions_cleanup_shape_check CHECK (
        jsonb_typeof(cleanup) = 'object'
        AND cleanup->>'status' IN ('pending', 'done', 'failed')
        AND jsonb_typeof(cleanup->'refs') = 'object')
);

CREATE INDEX idx_p0_media_sessions_open
    ON p0_media_sessions (state, updated_at)
    WHERE state NOT IN ('cleaned', 'failed');

CREATE TRIGGER trg_p0_media_sessions_updated_at
BEFORE UPDATE ON p0_media_sessions
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- media_evidence_id and its correlation are created once per identity.
CREATE FUNCTION p0_media_sessions_evidence_once() RETURNS trigger AS $$
BEGIN
    IF OLD.media_evidence_id IS NOT NULL AND (
        NEW.media_evidence_id IS DISTINCT FROM OLD.media_evidence_id
        OR NEW.first_broadcast_at IS DISTINCT FROM OLD.first_broadcast_at
        OR NEW.opening_turn_id IS DISTINCT FROM OLD.opening_turn_id
        OR NEW.media_utterance_id IS DISTINCT FROM OLD.media_utterance_id
        OR NEW.egress_id IS DISTINCT FROM OLD.egress_id) THEN
        RAISE EXCEPTION 'p0_media_sessions media evidence is immutable once created';
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER trg_p0_media_sessions_evidence_once
BEFORE UPDATE ON p0_media_sessions
FOR EACH ROW EXECUTE FUNCTION p0_media_sessions_evidence_once();

-- FORCE makes the policies bind the table owner too. The documented deployment connects
-- every service as the bootstrap/owner role, and an owner otherwise bypasses RLS, which
-- would make the tenant policies and the D3 view decorative. Every access therefore sets
-- app.current_tenant (transaction-local), except the one cross-tenant scan below.
ALTER TABLE p0_media_sessions ENABLE ROW LEVEL SECURITY;
ALTER TABLE p0_media_sessions FORCE ROW LEVEL SECURITY;

CREATE POLICY p0_media_sessions_tenant_isolation ON p0_media_sessions
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

-- Durable egress ledger (rounds 5 and 6): one row per egress start, written by the egress start under
-- the per-session egress lock. An INTENT row (state 'starting', egress_id 'pending:<key>') is written
-- BEFORE LiveKit is called, so a crash or a lost response cannot leave an egress without a row; it is
-- replaced by the real row (state 'started') after the start. Terminal-session cleanup skips only
-- sessions with no non-stopped row, a failed stop is recorded stop_pending (attempts, backoff), and the
-- scheduler reconciler retries rows of terminal sessions. Internal ops table: no URL or key.
-- Like every other table here: FORCEd tenant RLS (every repository call sets app.current_tenant);
-- the reconciler's one cross-tenant read is the definer function p0_egress_due_v1 below.
CREATE TABLE session_egress_ledger (
    tenant_id UUID NOT NULL,
    stream_session_id UUID NOT NULL,
    egress_id TEXT NOT NULL,
    -- The LiveKit room the egress was started in. Cleanup lists THIS room, never a re-resolved one (the AI
    -- runtime room resolver forgets a stopped runtime). Empty only for rows written before the column
    -- existed: an empty listing is then inconclusive and never closes the row.
    room_name TEXT NOT NULL DEFAULT '',
    state TEXT NOT NULL DEFAULT 'started',
    attempts INTEGER NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, stream_session_id, egress_id),
    FOREIGN KEY (tenant_id, stream_session_id) REFERENCES stream_sessions (tenant_id, id) ON DELETE CASCADE,
    CONSTRAINT session_egress_ledger_state_check CHECK (state IN ('starting', 'started', 'stop_pending', 'stopped'))
);
CREATE INDEX idx_session_egress_ledger_due ON session_egress_ledger (next_attempt_at) WHERE state <> 'stopped';

ALTER TABLE session_egress_ledger ENABLE ROW LEVEL SECURITY;
ALTER TABLE session_egress_ledger FORCE ROW LEVEL SECURITY;
CREATE POLICY session_egress_ledger_tenant_isolation ON session_egress_ledger
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

-- The media join worker lists work across tenants (ListMediaWork). There is NO policy opened by a
-- session setting: any role that can run SQL can SET a custom GUC, so a setting-gated policy is
-- no isolation at all (round-3 HIGH). The only cross-tenant path is the SECURITY DEFINER function
-- p0_media_work_v1 below, owned by a NOLOGIN scanner role, which
--   * is the only role the two scan policies apply to (nobody can log in or SET ROLE to it,
--     except a superuser or a role holding ADMIN OPTION on it, i.e. the role's creator),
--   * has SELECT on just the columns the function reads,
--   * returns only (tenant_id, session_id),
--   * is executable only by roles explicitly granted EXECUTE (revoked from PUBLIC).
-- The scanner role is named per database, p0_media_scanner_ + the first 16 hex chars of
-- sha256(database name) (a sanitized/truncated name collided, e.g. r46-col-a vs r46_col_a, and is
-- limited by the 63-byte identifier length): roles are cluster-wide,
-- and on PostgreSQL 16 a CREATEROLE role can only grant a role it created, so a shared name made
-- the migration fail for a second database migrated by a different CREATEROLE role (round 4 R1).
-- Needs PostgreSQL 16 (GRANT ... WITH SET) and a migration role that is a superuser or CREATEROLE.
DO $mig$
DECLARE
    scanner text := format('p0_media_scanner_%s',
        left(encode(sha256(convert_to(current_database(), 'UTF8')), 'hex'), 16));
    migrator text := current_user;
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = scanner) THEN
        EXECUTE format('CREATE ROLE %I NOLOGIN NOSUPERUSER NOBYPASSRLS NOINHERIT', scanner);
    END IF;
    BEGIN
        EXECUTE format('GRANT %I TO %I WITH SET TRUE', scanner, migrator);  -- only until the owner change below
    EXCEPTION WHEN insufficient_privilege THEN
        RAISE EXCEPTION 'role % already exists and % has no ADMIN OPTION on it. A superuser must run once: GRANT % TO % WITH ADMIN OPTION; (or DROP ROLE % if it is stale), then rerun this migration',
            quote_ident(scanner), quote_ident(migrator), quote_ident(scanner), quote_ident(migrator), quote_ident(scanner);
    END;

    EXECUTE format('GRANT SELECT (id, tenant_id, platform, status, catalog_preparation_mode, created_at, updated_at) ON public.stream_sessions TO %I', scanner);
    EXECUTE format('GRANT SELECT (tenant_id, stream_session_id, state, next_attempt_at) ON public.session_egress_ledger TO %I', scanner);
    EXECUTE format('GRANT SELECT (id, tenant_id, stream_session_id, state, updated_at) ON public.p0_media_sessions TO %I', scanner);
    EXECUTE format('CREATE POLICY p0_media_sessions_scanner_select ON public.p0_media_sessions FOR SELECT TO %I USING (true)', scanner);
    EXECUTE format('CREATE POLICY stream_sessions_p0_media_scanner_select ON public.stream_sessions FOR SELECT TO %I USING (platform = ''facebook'' OR status IN (''ended'', ''failed'', ''canceled''))', scanner);
    EXECUTE format('CREATE POLICY session_egress_ledger_scanner_select ON public.session_egress_ledger FOR SELECT TO %I USING (true)', scanner);

    -- Fair rotation: least recently touched first (a claim bumps p0_media_sessions.updated_at, and
    -- sessions without a media row sort first), so a batch smaller than the backlog cannot starve.
    CREATE FUNCTION public.p0_media_work_v1(p_limit integer)
    RETURNS TABLE (tenant_id uuid, session_id uuid)
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path = pg_catalog, pg_temp
    AS $fn$
        SELECT s.tenant_id, s.id
        FROM public.stream_sessions s
        LEFT JOIN public.p0_media_sessions m ON m.tenant_id = s.tenant_id AND m.stream_session_id = s.id
        WHERE s.platform = 'facebook' AND s.catalog_preparation_mode <> 'legacy'
          AND (s.status IN ('preparing', 'ready', 'live', 'paused')
               OR (s.status IN ('ending', 'failed', 'canceled', 'ended')
                   AND m.id IS NOT NULL AND m.state NOT IN ('cleaned', 'failed')))
        GROUP BY s.tenant_id, s.id
        ORDER BY COALESCE(max(m.updated_at), '-infinity'::timestamptz), min(s.created_at), s.id
        LIMIT LEAST(GREATEST(COALESCE(p_limit, 25), 1), 200)
    $fn$;
    -- The reconciler's cross-tenant read: due, non-stopped ledger rows of terminal sessions (not in the
    -- last 10 s), oldest due first. Database time throughout. Returns only (tenant_id, session_id).
    CREATE FUNCTION public.p0_egress_due_v1(p_limit integer)
    RETURNS TABLE (tenant_id uuid, session_id uuid)
    LANGUAGE sql STABLE SECURITY DEFINER
    SET search_path = pg_catalog, pg_temp
    AS $fn$
        SELECT l.tenant_id, l.stream_session_id
        FROM public.session_egress_ledger l
        JOIN public.stream_sessions s ON s.tenant_id = l.tenant_id AND s.id = l.stream_session_id
        WHERE l.state <> 'stopped' AND l.next_attempt_at <= now()
          AND s.status IN ('ended', 'failed', 'canceled') AND s.updated_at <= now() - interval '10 seconds'
        GROUP BY l.tenant_id, l.stream_session_id
        ORDER BY min(l.next_attempt_at), l.stream_session_id
        LIMIT LEAST(GREATEST(COALESCE(p_limit, 25), 1), 200)
    $fn$;
    REVOKE ALL ON FUNCTION public.p0_egress_due_v1(integer) FROM PUBLIC;
    REVOKE ALL ON FUNCTION public.p0_media_work_v1(integer) FROM PUBLIC;
    EXECUTE format('GRANT CREATE ON SCHEMA public TO %I', scanner);  -- required to receive ownership (PostgreSQL 15+)
    EXECUTE format('ALTER FUNCTION public.p0_media_work_v1(integer) OWNER TO %I', scanner);
    EXECUTE format('ALTER FUNCTION public.p0_egress_due_v1(integer) OWNER TO %I', scanner);
    EXECUTE format('REVOKE CREATE ON SCHEMA public FROM %I', scanner);
    -- The owner change discards the old owner's ACL entry, so the migration role (the service role in
    -- an owner-shaped deployment) gets EXECUTE, with grant option for worker roles, as the new owner.
    EXECUTE format('SET ROLE %I', scanner);
    EXECUTE format('GRANT EXECUTE ON FUNCTION public.p0_media_work_v1(integer) TO %I WITH GRANT OPTION', migrator);
    EXECUTE format('GRANT EXECUTE ON FUNCTION public.p0_egress_due_v1(integer) TO %I WITH GRANT OPTION', migrator);
    RESET ROLE;
    -- Drop the temporary SET-able membership. A creating CREATEROLE role keeps the ADMIN OPTION that
    -- PostgreSQL gave it at CREATE ROLE (it cannot be revoked without a superuser); see the runbook.
    EXECUTE format('REVOKE %I FROM %I', scanner, migrator);
END $mig$;

CREATE TABLE p0_media_health_intervals (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL,
    stream_session_id UUID NOT NULL,
    generation TEXT NOT NULL,
    source TEXT NOT NULL,
    reason TEXT NOT NULL,
    started_at TIMESTAMPTZ NOT NULL,
    ended_at TIMESTAMPTZ,
    CONSTRAINT p0_media_health_intervals_session_fk
        FOREIGN KEY (tenant_id, stream_session_id, generation)
        REFERENCES p0_media_sessions (tenant_id, stream_session_id, generation) ON DELETE CASCADE,
    CONSTRAINT p0_media_health_intervals_source_check CHECK (source IN ('media', 'platform')),
    CONSTRAINT p0_media_health_intervals_order_check CHECK (ended_at IS NULL OR ended_at >= started_at),
    CONSTRAINT p0_media_health_intervals_unique UNIQUE (tenant_id, stream_session_id, generation, source, started_at)
);

-- At most one open interval per identity and source.
CREATE UNIQUE INDEX idx_p0_media_health_intervals_one_open
    ON p0_media_health_intervals (tenant_id, stream_session_id, generation, source)
    WHERE ended_at IS NULL;

-- The only permitted edit is closing an open interval once.
CREATE FUNCTION p0_media_health_intervals_close_only() RETURNS trigger AS $$
BEGIN
    IF OLD.ended_at IS NOT NULL
       OR NEW.ended_at IS NULL
       OR NEW.id IS DISTINCT FROM OLD.id
       OR NEW.tenant_id IS DISTINCT FROM OLD.tenant_id
       OR NEW.stream_session_id IS DISTINCT FROM OLD.stream_session_id
       OR NEW.generation IS DISTINCT FROM OLD.generation
       OR NEW.source IS DISTINCT FROM OLD.source
       OR NEW.reason IS DISTINCT FROM OLD.reason
       OR NEW.started_at IS DISTINCT FROM OLD.started_at THEN
        RAISE EXCEPTION 'p0_media_health_intervals may only be closed once';
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER trg_p0_media_health_intervals_close_only
BEFORE UPDATE ON p0_media_health_intervals
FOR EACH ROW EXECUTE FUNCTION p0_media_health_intervals_close_only();

ALTER TABLE p0_media_health_intervals ENABLE ROW LEVEL SECURITY;
ALTER TABLE p0_media_health_intervals FORCE ROW LEVEL SECURITY;

CREATE POLICY p0_media_health_intervals_tenant_isolation ON p0_media_health_intervals
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

-- D3: read-only projection usage-service may SELECT. It exposes no URL, key or
-- health detail, only the correlated first-broadcast identity and the last time
-- each source was positively observed healthy. security_invoker (PostgreSQL 15+,
-- production is 16) makes the base table's tenant RLS apply to the reader; without
-- it the view runs as its owner and shows every tenant (F5). Because the base tables are
-- FORCEd, this also holds when the reader is the table owner: a reader must set
-- app.current_tenant (as usage-service already does) and sees only that tenant, or nothing.
CREATE VIEW p0_media_evidence_v1 WITH (security_invoker = true) AS
SELECT media_evidence_id,
       tenant_id,
       stream_session_id AS business_session_id,
       runtime_session_id,
       generation,
       first_broadcast_at,
       destination_id,
       egress_id,
       media_last_ok_at,
       platform_last_ok_at
FROM p0_media_sessions
WHERE media_evidence_id IS NOT NULL AND first_broadcast_at IS NOT NULL;

COMMENT ON VIEW p0_media_evidence_v1 IS
    'D3 for usage. Unusable time = p0_media_health_intervals. Time after first_broadcast_at that is neither inside an interval nor covered by media_last_ok_at/platform_last_ok_at (observations are polled every P0_MEDIA_JOIN_INTERVAL) is UNKNOWN, not billable-healthy.';

COMMENT ON TABLE p0_media_sessions IS
    'P0-FB-010 D5: one server-owned media join per Facebook P0 execution generation. No stream key or URL is stored.';
COMMENT ON TABLE p0_media_health_intervals IS
    'P0-FB-010 D5: API-owned media/platform unusable intervals (FLAG-010-1); close-once.';
