-- P0-FB-018 slices S1-S4 / C-USAGE-EVIDENCE-001: Live Credit evidence intake, append-only
-- ledger (exact milliseconds), per-session meters and bounded budget leases.
-- DISABLED slice: nothing reads or writes these tables unless usage-service runs with
-- LIVE_CREDIT_ENABLED=true. The vendor-COGS ledger (billing_usage_*) and the USD budget tables are
-- not touched; Live Credits never share rows with vendor units.
--
-- Tenant isolation: RLS keyed on app.current_tenant, as 000014. The ledger and leases are also
-- FORCEd, so the policies bind a table owner. The intake and meters tables are ENABLEd only: the
-- cross-tenant scans below are SECURITY DEFINER functions owned by the migration role that must
-- read them across tenants, and a FORCEd table would hide every row from the owner.
-- app.current_tenant is a settable GUC, so RLS alone is not tenant authorization; see
-- docs/runbooks/live-credit-ledger.md.

CREATE TABLE live_credit_evidence_intake (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id),
    webhook_event_id UUID NOT NULL,
    status VARCHAR(16) NOT NULL,
    status_reason VARCHAR(255) NOT NULL DEFAULT '',
    business_session_id VARCHAR(255),
    runtime_session_id VARCHAR(255),
    generation VARCHAR(255),
    kind VARCHAR(64),
    interval_kind VARCHAR(64),
    interval_id VARCHAR(67),
    boundary VARCHAR(16),
    usage_sequence BIGINT,
    occurred_at TIMESTAMP WITH TIME ZONE,
    health_source VARCHAR(16),
    reason_code VARCHAR(64),
    media_evidence_id VARCHAR(255),
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT live_credit_intake_webhook_unique UNIQUE (webhook_event_id),
    CONSTRAINT live_credit_intake_status_check CHECK (
        status IN ('accepted', 'duplicate', 'conflict', 'stale', 'invalid')
    ),
    CONSTRAINT live_credit_intake_parsed_check CHECK (
        status = 'invalid' OR (
            business_session_id IS NOT NULL AND runtime_session_id IS NOT NULL AND generation IS NOT NULL
            AND kind IS NOT NULL AND interval_kind IS NOT NULL AND interval_id IS NOT NULL
            AND boundary IS NOT NULL AND usage_sequence IS NOT NULL AND usage_sequence > 0
            AND occurred_at IS NOT NULL
        )
    )
);

-- Semantic dedup: one accepted fact per (identity, interval_id, boundary), whatever its event id,
-- and one accepted fact per usage_sequence of an identity.
CREATE UNIQUE INDEX idx_live_credit_intake_fact
    ON live_credit_evidence_intake (tenant_id, business_session_id, runtime_session_id, generation, interval_id, boundary)
    WHERE status = 'accepted';
CREATE UNIQUE INDEX idx_live_credit_intake_sequence
    ON live_credit_evidence_intake (tenant_id, business_session_id, runtime_session_id, generation, usage_sequence)
    WHERE status = 'accepted';

CREATE TABLE live_credit_ledger_entries (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id),
    business_session_id VARCHAR(255),
    runtime_session_id VARCHAR(255),
    generation VARCHAR(255),
    entry_kind VARCHAR(16) NOT NULL,
    direction VARCHAR(8) NOT NULL,
    amount_ms BIGINT NOT NULL,
    settled_through TIMESTAMP WITH TIME ZONE,
    basis JSONB NOT NULL DEFAULT '{}'::jsonb,
    reason_code VARCHAR(64) NOT NULL DEFAULT '',
    actor_id VARCHAR(255) NOT NULL DEFAULT '',
    idempotency_key VARCHAR(255) NOT NULL,
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT live_credit_ledger_idempotency UNIQUE (tenant_id, idempotency_key),
    CONSTRAINT live_credit_ledger_kind_check CHECK (entry_kind IN ('grant', 'usage', 'adjustment')),
    CONSTRAINT live_credit_ledger_direction_check CHECK (direction IN ('debit', 'credit')),
    CONSTRAINT live_credit_ledger_amount_check CHECK (amount_ms >= 0),
    CONSTRAINT live_credit_ledger_shape_check CHECK (
        (entry_kind = 'grant' AND direction = 'credit' AND amount_ms > 0
            AND business_session_id IS NULL AND runtime_session_id IS NULL AND generation IS NULL
            AND actor_id <> '' AND reason_code <> '')
        OR (entry_kind = 'usage' AND direction = 'debit' AND amount_ms > 0
            AND business_session_id IS NOT NULL AND runtime_session_id IS NOT NULL AND generation IS NOT NULL)
        OR (entry_kind = 'adjustment' AND reason_code <> ''
            AND business_session_id IS NOT NULL AND runtime_session_id IS NOT NULL AND generation IS NOT NULL)
    ),
    CONSTRAINT live_credit_ledger_basis_check CHECK (
        jsonb_typeof(basis) = 'object' AND octet_length(basis::text) <= 65536
    )
);

CREATE INDEX idx_live_credit_ledger_session
    ON live_credit_ledger_entries (tenant_id, business_session_id, created_at DESC);

CREATE TABLE live_credit_session_meters (
    tenant_id UUID NOT NULL REFERENCES tenants(id),
    business_session_id VARCHAR(255) NOT NULL,
    runtime_session_id VARCHAR(255) NOT NULL,
    generation VARCHAR(255) NOT NULL,
    billed_ms_total BIGINT NOT NULL DEFAULT 0,
    settled_through TIMESTAMP WITH TIME ZONE,
    last_liveness_at TIMESTAMP WITH TIME ZONE,
    stop_state VARCHAR(32) NOT NULL DEFAULT 'none',
    finalized_at TIMESTAMP WITH TIME ZONE,
    -- Set by an accepted intake row in the SAME transaction, cleared by the settlement that reads it:
    -- late evidence for a finalized meter is never lost to a crash between intake and settlement.
    needs_settle BOOLEAN NOT NULL DEFAULT false,
    -- The injected clock of the last settlement: a later settler never settles through an earlier now.
    settled_at TIMESTAMP WITH TIME ZONE,
    -- Counts settlements that appended a ledger entry; part of the settlement idempotency key so a
    -- total that recurs after correction cycles cannot collide with an earlier key.
    settle_seq BIGINT NOT NULL DEFAULT 0,
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (tenant_id, business_session_id, runtime_session_id, generation),
    CONSTRAINT live_credit_meters_billed_check CHECK (billed_ms_total >= 0),
    CONSTRAINT live_credit_meters_stop_check CHECK (
        stop_state IN ('none', 'entitlement_exhausted', 'end_requested', 'emergency_end_requested')
    )
);

CREATE INDEX idx_live_credit_meters_open
    ON live_credit_session_meters (updated_at) WHERE finalized_at IS NULL OR needs_settle;

CREATE TRIGGER trg_live_credit_meters_updated_at
BEFORE UPDATE ON live_credit_session_meters
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- 010 keeps only the LATEST ok observation per source (media_last_ok_at / platform_last_ok_at).
-- Settlement samples those values and keeps every distinct one here, so coverage of live time can be
-- rebuilt as the union of [ok_at, ok_at + horizon]. A missed intermediate observation can only make
-- the charge lower. Append-only.
CREATE TABLE live_credit_health_observations (
    tenant_id UUID NOT NULL REFERENCES tenants(id),
    business_session_id VARCHAR(255) NOT NULL,
    runtime_session_id VARCHAR(255) NOT NULL,
    generation VARCHAR(255) NOT NULL,
    source VARCHAR(16) NOT NULL,
    ok_at TIMESTAMP WITH TIME ZONE NOT NULL,
    recorded_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (tenant_id, business_session_id, runtime_session_id, generation, source, ok_at),
    CONSTRAINT live_credit_health_source_check CHECK (source IN ('media', 'platform'))
);

CREATE TABLE live_credit_leases (
    lease_id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id),
    business_session_id VARCHAR(255) NOT NULL,
    runtime_session_id VARCHAR(255) NOT NULL,
    generation VARCHAR(255) NOT NULL,
    sequence BIGINT NOT NULL,
    request_key VARCHAR(255) NOT NULL,
    final BOOLEAN NOT NULL DEFAULT false,
    granted_ms BIGINT NOT NULL,
    granted_until TIMESTAMP WITH TIME ZONE NOT NULL,
    status VARCHAR(16) NOT NULL DEFAULT 'active',
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT live_credit_leases_request_unique UNIQUE (tenant_id, request_key),
    CONSTRAINT live_credit_leases_sequence_unique
        UNIQUE (tenant_id, business_session_id, runtime_session_id, generation, sequence),
    CONSTRAINT live_credit_leases_sequence_check CHECK (sequence > 0 AND granted_ms > 0),
    CONSTRAINT live_credit_leases_status_check CHECK (status IN ('active', 'superseded', 'expired', 'released'))
);

CREATE INDEX idx_live_credit_leases_active
    ON live_credit_leases (tenant_id, granted_until) WHERE status = 'active';

CREATE TRIGGER trg_live_credit_leases_updated_at
BEFORE UPDATE ON live_credit_leases
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- Append-only: a correction is a new adjustment entry, never an edit (DR-PRICING-002).
CREATE TRIGGER trg_live_credit_intake_no_update
BEFORE UPDATE ON live_credit_evidence_intake
FOR EACH ROW EXECUTE FUNCTION prevent_billing_usage_mutation();
CREATE TRIGGER trg_live_credit_intake_no_delete
BEFORE DELETE ON live_credit_evidence_intake
FOR EACH ROW EXECUTE FUNCTION prevent_billing_usage_mutation();
CREATE TRIGGER trg_live_credit_health_no_update
BEFORE UPDATE ON live_credit_health_observations
FOR EACH ROW EXECUTE FUNCTION prevent_billing_usage_mutation();
CREATE TRIGGER trg_live_credit_health_no_delete
BEFORE DELETE ON live_credit_health_observations
FOR EACH ROW EXECUTE FUNCTION prevent_billing_usage_mutation();
-- TRUNCATE bypasses row triggers: block it too.
CREATE TRIGGER trg_live_credit_intake_no_truncate
BEFORE TRUNCATE ON live_credit_evidence_intake
FOR EACH STATEMENT EXECUTE FUNCTION prevent_billing_usage_mutation();
CREATE TRIGGER trg_live_credit_ledger_no_truncate
BEFORE TRUNCATE ON live_credit_ledger_entries
FOR EACH STATEMENT EXECUTE FUNCTION prevent_billing_usage_mutation();
CREATE TRIGGER trg_live_credit_health_no_truncate
BEFORE TRUNCATE ON live_credit_health_observations
FOR EACH STATEMENT EXECUTE FUNCTION prevent_billing_usage_mutation();
CREATE TRIGGER trg_live_credit_ledger_no_update
BEFORE UPDATE ON live_credit_ledger_entries
FOR EACH ROW EXECUTE FUNCTION prevent_billing_usage_mutation();
CREATE TRIGGER trg_live_credit_ledger_no_delete
BEFORE DELETE ON live_credit_ledger_entries
FOR EACH ROW EXECUTE FUNCTION prevent_billing_usage_mutation();

ALTER TABLE live_credit_evidence_intake ENABLE ROW LEVEL SECURITY;
ALTER TABLE live_credit_ledger_entries ENABLE ROW LEVEL SECURITY;
ALTER TABLE live_credit_ledger_entries FORCE ROW LEVEL SECURITY;
ALTER TABLE live_credit_session_meters ENABLE ROW LEVEL SECURITY;
ALTER TABLE live_credit_health_observations ENABLE ROW LEVEL SECURITY;
ALTER TABLE live_credit_health_observations FORCE ROW LEVEL SECURITY;
ALTER TABLE live_credit_leases ENABLE ROW LEVEL SECURITY;
ALTER TABLE live_credit_leases FORCE ROW LEVEL SECURITY;

CREATE POLICY live_credit_intake_tenant_isolation ON live_credit_evidence_intake
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);
CREATE POLICY live_credit_ledger_tenant_isolation ON live_credit_ledger_entries
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);
CREATE POLICY live_credit_meters_tenant_isolation ON live_credit_session_meters
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);
CREATE POLICY live_credit_health_tenant_isolation ON live_credit_health_observations
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);
CREATE POLICY live_credit_leases_tenant_isolation ON live_credit_leases
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

-- The intake worker's one cross-tenant read: stored, signature-valid usage-evidence claim rows (any
-- status: the claim is durable at 202 whatever processing did) that have no intake row yet. An
-- anti-join, not a timestamp cursor, so late or reprocessed rows are never skipped. Read-only on
-- ai-connector's webhook_events. Runs as the function owner (the migration role, which owns
-- webhook_events), because the table's tenant RLS would otherwise show it nothing.
CREATE FUNCTION live_credit_pending_evidence_v1(p_limit integer)
RETURNS TABLE (webhook_event_id uuid, tenant_id uuid, event_id text, received_at timestamptz, raw_payload jsonb)
LANGUAGE sql STABLE SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $fn$
    SELECT w.id, w.tenant_id, w.event_id::text, w.received_at, w.raw_payload
      FROM public.webhook_events w
     WHERE w.source = 'ai_runtime'
       AND w.event_type = 'ai.execution.usage_evidence'
       AND w.signature_valid
       AND NOT EXISTS (SELECT 1 FROM public.live_credit_evidence_intake i WHERE i.webhook_event_id = w.id)
     ORDER BY w.received_at, w.id
     LIMIT LEAST(GREATEST(COALESCE(p_limit, 100), 1), 500)
$fn$;

-- The identity the API currently binds to a runtime session id (generation is NULL until the API
-- has recorded it). Returns nothing for an unknown runtime session.
CREATE FUNCTION live_credit_bind_v1(p_runtime_session_id text)
RETURNS TABLE (tenant_id uuid, business_session_id text, generation text)
LANGUAGE sql STABLE SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $fn$
    SELECT s.tenant_id, s.stream_session_id::text, s.metadata ->> 'execution_generation'
      FROM public.ai_runtime_sessions s
     WHERE s.runtime_session_id = p_runtime_session_id
$fn$;

-- The settlement worker's cross-tenant read: identities whose meter is not finalized (time can
-- still pass: an open session, or a gap whose reconciliation wait has not run out) or is dirty
-- (late evidence was accepted after the last settlement). Least recently
-- settled first, so a batch smaller than the backlog cannot starve.
CREATE FUNCTION live_credit_open_meters_v1(p_limit integer)
RETURNS TABLE (tenant_id uuid, business_session_id text, runtime_session_id text, generation text)
LANGUAGE sql STABLE SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $fn$
    SELECT m.tenant_id, m.business_session_id::text, m.runtime_session_id::text, m.generation::text
      FROM public.live_credit_session_meters m
     WHERE m.finalized_at IS NULL OR m.needs_settle
     ORDER BY m.updated_at, m.business_session_id
     LIMIT LEAST(GREATEST(COALESCE(p_limit, 100), 1), 500)
$fn$;

REVOKE ALL ON FUNCTION live_credit_open_meters_v1(integer) FROM PUBLIC;
REVOKE ALL ON FUNCTION live_credit_pending_evidence_v1(integer) FROM PUBLIC;
REVOKE ALL ON FUNCTION live_credit_bind_v1(text) FROM PUBLIC;

COMMENT ON TABLE live_credit_ledger_entries IS
    'P0-FB-018 Live Credit ledger in exact milliseconds (H1), append-only. Separate from billing_usage_ledger_entries (vendor COGS).';
COMMENT ON TABLE live_credit_evidence_intake IS
    'P0-FB-018 intake of ai.execution.usage_evidence rows from webhook_events; append-only; accepted rows are the only billable input.';
