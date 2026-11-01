-- "Chốt qua comment" minimal slice: closed-intent tracking from live comments. Additive only: five new tables, no
-- existing table, column, row or policy changes. Nothing here is a sale (no stock, reservation or revenue).
--
-- PRIVACY: no comment text, author name, author id, phone, link or other identity is stored. A result keeps only the
-- code, quantity, time and a reason code. order_intent_claims.actor_key is an HMAC under a per-session secret
-- (session_order_settings.secret); both are deleted 24 h after the session ends, the frozen distinct count stays in
-- order_intent_stats. Results are kept at most 90 days from tracking start (expires_at).
--
-- Written and read only by ai-connector-service. Every statement filters by tenant_id explicitly; RLS is ENABLE (not
-- FORCE) like 000015/000081, so a tenant-scoped, non-owner role sees only rows of app.current_tenant.
-- Re-runnable: the down migration keeps the tables when results exist, so this file must apply over them.
SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS session_order_settings (
    session_id UUID PRIMARY KEY,
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    enabled BOOLEAN NOT NULL DEFAULT FALSE,
    -- 32 random bytes, the HMAC key of actor_key. NULL before first enable and after the 24 h post-session purge.
    secret BYTEA,
    tracking_started_at TIMESTAMPTZ,
    expires_at TIMESTAMPTZ,
    watermark BIGINT NOT NULL DEFAULT 0,
    -- The same source key arrived again with a different parse: ignored, only counted here.
    source_conflicts INTEGER NOT NULL DEFAULT 0,
    last_recorded_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT session_order_settings_tenant_session_unique UNIQUE (tenant_id, session_id),
    CONSTRAINT session_order_settings_session_fk FOREIGN KEY (tenant_id, session_id)
        REFERENCES stream_sessions (tenant_id, id) ON DELETE CASCADE,
    CONSTRAINT session_order_settings_secret_check CHECK (secret IS NULL OR octet_length(secret) = 32),
    CONSTRAINT session_order_settings_window_check CHECK (
        (tracking_started_at IS NULL) = (expires_at IS NULL)
        AND (expires_at IS NULL OR expires_at > tracking_started_at)),
    CONSTRAINT session_order_settings_counters_check CHECK (watermark >= 0 AND source_conflicts >= 0)
);

CREATE TABLE IF NOT EXISTS session_order_codes (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL,
    session_id UUID NOT NULL,
    session_product_id UUID NOT NULL REFERENCES stream_session_products(id) ON DELETE CASCADE,
    product_id UUID NOT NULL,
    code VARCHAR(8) NOT NULL,
    accepting BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT session_order_codes_settings_fk FOREIGN KEY (tenant_id, session_id)
        REFERENCES session_order_settings (tenant_id, session_id) ON DELETE CASCADE,
    CONSTRAINT session_order_codes_product_unique UNIQUE (tenant_id, session_id, session_product_id),
    CONSTRAINT session_order_codes_code_check CHECK (code ~ '^[A-Z][A-Z0-9]{1,7}$')
);

CREATE UNIQUE INDEX IF NOT EXISTS uq_session_order_codes_code
    ON session_order_codes (tenant_id, session_id, upper(code));

CREATE TABLE IF NOT EXISTS order_intent_results (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL,
    session_id UUID NOT NULL,
    -- sha256(tenant, session, platform comment key) in hex: one result per source comment, redelivery is a no-op.
    source_hash CHAR(64) NOT NULL,
    code_id UUID REFERENCES session_order_codes(id) ON DELETE SET NULL,
    status VARCHAR(16) NOT NULL,
    quantity INTEGER NOT NULL DEFAULT 0,
    identity_mode VARCHAR(8) NOT NULL,
    -- A fixed reason code, never viewer text.
    reason VARCHAR(40) NOT NULL DEFAULT '',
    occurred_at TIMESTAMPTZ NOT NULL,
    recorded_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    expires_at TIMESTAMPTZ NOT NULL,
    CONSTRAINT order_intent_results_settings_fk FOREIGN KEY (tenant_id, session_id)
        REFERENCES session_order_settings (tenant_id, session_id) ON DELETE CASCADE,
    CONSTRAINT order_intent_results_source_unique UNIQUE (tenant_id, session_id, source_hash),
    CONSTRAINT order_intent_results_hash_check CHECK (source_hash ~ '^[0-9a-f]{64}$'),
    CONSTRAINT order_intent_results_status_check CHECK (status IN ('recorded', 'repeat', 'needs_info', 'needs_review', 'ignored')),
    CONSTRAINT order_intent_results_identity_check CHECK (identity_mode IN ('known', 'hidden')),
    CONSTRAINT order_intent_results_reason_check CHECK (reason ~ '^[a-z_]{0,40}$'),
    CONSTRAINT order_intent_results_quantity_check CHECK (
        (status IN ('recorded', 'repeat') AND quantity BETWEEN 1 AND 10)
        OR (status NOT IN ('recorded', 'repeat') AND quantity = 0))
);

CREATE INDEX IF NOT EXISTS idx_order_intent_results_expires ON order_intent_results (expires_at);

CREATE TABLE IF NOT EXISTS order_intent_claims (
    tenant_id UUID NOT NULL,
    session_id UUID NOT NULL,
    actor_key BYTEA NOT NULL,
    code_id UUID NOT NULL REFERENCES session_order_codes(id) ON DELETE CASCADE,
    quantity INTEGER NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    -- At most one recorded closing per person per code.
    PRIMARY KEY (tenant_id, session_id, actor_key, code_id),
    CONSTRAINT order_intent_claims_settings_fk FOREIGN KEY (tenant_id, session_id)
        REFERENCES session_order_settings (tenant_id, session_id) ON DELETE CASCADE,
    CONSTRAINT order_intent_claims_key_check CHECK (octet_length(actor_key) = 32),
    CONSTRAINT order_intent_claims_quantity_check CHECK (quantity BETWEEN 1 AND 10)
);

CREATE INDEX IF NOT EXISTS idx_order_intent_claims_code ON order_intent_claims (code_id);

-- One row per code (code_id set) plus one session-total row (code_id NULL). Updated in the result's transaction.
CREATE TABLE IF NOT EXISTS order_intent_stats (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL,
    session_id UUID NOT NULL,
    code_id UUID REFERENCES session_order_codes(id) ON DELETE CASCADE,
    recorded_comments INTEGER NOT NULL DEFAULT 0,
    recorded_quantity INTEGER NOT NULL DEFAULT 0,
    known_people INTEGER NOT NULL DEFAULT 0,
    hidden_comments INTEGER NOT NULL DEFAULT 0,
    needs_info INTEGER NOT NULL DEFAULT 0,
    needs_review INTEGER NOT NULL DEFAULT 0,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT order_intent_stats_settings_fk FOREIGN KEY (tenant_id, session_id)
        REFERENCES session_order_settings (tenant_id, session_id) ON DELETE CASCADE,
    CONSTRAINT order_intent_stats_nonneg_check CHECK (recorded_comments >= 0 AND recorded_quantity >= 0
        AND known_people >= 0 AND hidden_comments >= 0 AND needs_info >= 0 AND needs_review >= 0)
);

CREATE UNIQUE INDEX IF NOT EXISTS uq_order_intent_stats_code
    ON order_intent_stats (tenant_id, session_id, code_id) WHERE code_id IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS uq_order_intent_stats_session
    ON order_intent_stats (tenant_id, session_id) WHERE code_id IS NULL;

ALTER TABLE session_order_settings ENABLE ROW LEVEL SECURITY;
ALTER TABLE session_order_codes ENABLE ROW LEVEL SECURITY;
ALTER TABLE order_intent_results ENABLE ROW LEVEL SECURITY;
ALTER TABLE order_intent_claims ENABLE ROW LEVEL SECURITY;
ALTER TABLE order_intent_stats ENABLE ROW LEVEL SECURITY;

DROP POLICY IF EXISTS session_order_settings_tenant_isolation ON session_order_settings;
CREATE POLICY session_order_settings_tenant_isolation ON session_order_settings
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

DROP POLICY IF EXISTS session_order_codes_tenant_isolation ON session_order_codes;
CREATE POLICY session_order_codes_tenant_isolation ON session_order_codes
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

DROP POLICY IF EXISTS order_intent_results_tenant_isolation ON order_intent_results;
CREATE POLICY order_intent_results_tenant_isolation ON order_intent_results
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

DROP POLICY IF EXISTS order_intent_claims_tenant_isolation ON order_intent_claims;
CREATE POLICY order_intent_claims_tenant_isolation ON order_intent_claims
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

DROP POLICY IF EXISTS order_intent_stats_tenant_isolation ON order_intent_stats;
CREATE POLICY order_intent_stats_tenant_isolation ON order_intent_stats
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

REVOKE ALL ON session_order_settings, session_order_codes, order_intent_results, order_intent_claims, order_intent_stats FROM PUBLIC;

-- Retention sweep across tenants. A non-owner service role sees no row without app.current_tenant, so the sweep is a
-- narrow SECURITY DEFINER function owned by the migrator (the table owner; RLS is not forced): it only deletes person
-- keys and secrets of sessions that ended more than 24 h ago or whose retention expired, and results past
-- expires_at, and returns three counts. EXECUTE is revoked from PUBLIC; grant it to a non-owner service role
-- (docs/runbooks/order-comment-tracking.md).
-- The caller's p_now is never trusted beyond the database clock (LEAST with now()): a role holding EXECUTE cannot
-- purge live data by passing a future time.
-- KEEP IN SYNC: the "session ended at" expression below must match orderSessionEndedAtSQL in
-- cmd/ai-connector-service/internal/repository/postgres_order_tracking.go.
CREATE OR REPLACE FUNCTION public.order_tracking_sweep_v1(p_now timestamptz)
RETURNS TABLE (claims_deleted bigint, secrets_cleared bigint, results_deleted bigint)
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $fn$
DECLARE
    v_now timestamptz := LEAST(COALESCE(p_now, now()), now());
    c bigint;
    s bigint;
    r bigint;
BEGIN
    DELETE FROM public.order_intent_claims cl
    USING public.session_order_settings st, public.stream_sessions ss
    WHERE st.tenant_id = cl.tenant_id AND st.session_id = cl.session_id
      AND ss.tenant_id = cl.tenant_id AND ss.id = cl.session_id
      AND (st.expires_at < v_now
           OR COALESCE(ss.actual_end_at, CASE WHEN ss.status IN ('ended', 'failed', 'canceled') THEN ss.updated_at END) < v_now - interval '24 hours');
    GET DIAGNOSTICS c = ROW_COUNT;
    UPDATE public.session_order_settings st SET secret = NULL, updated_at = v_now
    FROM public.stream_sessions ss
    WHERE ss.tenant_id = st.tenant_id AND ss.id = st.session_id AND st.secret IS NOT NULL
      AND (st.expires_at < v_now
           OR COALESCE(ss.actual_end_at, CASE WHEN ss.status IN ('ended', 'failed', 'canceled') THEN ss.updated_at END) < v_now - interval '24 hours');
    GET DIAGNOSTICS s = ROW_COUNT;
    DELETE FROM public.order_intent_results WHERE expires_at < v_now;
    GET DIAGNOSTICS r = ROW_COUNT;
    RETURN QUERY SELECT c, s, r;
END
$fn$;

REVOKE ALL ON FUNCTION public.order_tracking_sweep_v1(timestamptz) FROM PUBLIC;
