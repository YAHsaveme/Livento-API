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

-- The media join worker lists work across tenants (ListMediaWork). That is the only
-- cross-tenant path: a SELECT-only policy opened by a transaction-local setting that
-- only that query sets. Writes always stay tenant-scoped.
CREATE POLICY p0_media_sessions_worker_scan ON p0_media_sessions FOR SELECT
    USING (current_setting('app.p0_media_scan', true) = 'on');

-- Same scan on the session table, narrowed to Facebook, so a non-owner service role
-- can list work. Additive: the owner already bypasses stream_sessions RLS (not forced there).
CREATE POLICY stream_sessions_p0_media_scan ON stream_sessions FOR SELECT
    USING (platform = 'facebook' AND current_setting('app.p0_media_scan', true) = 'on');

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
