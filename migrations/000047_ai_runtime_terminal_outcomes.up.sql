-- P0-FB-019 / C-TERMINAL-001: durable terminal outcome storage (DISABLED slice).
-- Provisional number: renumbered at merge (Parallel Lanes 2.5). The tables are
-- written only by the internal terminal callback, which rejects every call
-- until AI_EXECUTION_TERMINAL_ENABLED is set. Nothing here touches
-- stream_sessions, credits or the legacy EmergencyStop -> failed mapping.
--
-- At most one terminal record exists per (tenant, business session, generation).
-- The terminal core is immutable in the database itself (trigger); only the
-- cleanup columns, evidence_refs and reconciled_at can change, monotonically.
-- Rejected or late evidence is appended to ai_runtime_terminal_events.
--
-- Tenant isolation: RLS is enabled AND forced, keyed on app.current_tenant.
-- app.current_tenant is a settable GUC, so RLS alone is NOT tenant
-- authorization; see docs/runbooks/terminal-outcomes.md. The writer derives the
-- tenant from ai_runtime_sessions through ai_runtime_terminal_bind(), a narrow
-- SECURITY DEFINER lookup, and never from the request body.
--
-- History is durable: neither table cascades from tenants. Deleting a tenant
-- that has terminal history fails until the history is archived (runbook).

CREATE TABLE ai_runtime_terminal_outcomes (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id),
    stream_session_id UUID NOT NULL,
    generation VARCHAR(255) NOT NULL,
    runtime_session_id VARCHAR(255) NOT NULL,
    terminal_record_id VARCHAR(67) NOT NULL,
    record_hash CHAR(64) NOT NULL,
    terminal_phase VARCHAR(16) NOT NULL,
    reason_code VARCHAR(64) NOT NULL,
    failure_class VARCHAR(32),
    business_outcome VARCHAR(16) NOT NULL,
    source VARCHAR(32) NOT NULL,
    command_id VARCHAR(255),
    actor_id VARCHAR(255),
    terminal_sequence BIGINT NOT NULL,
    first_ai_broadcast BOOLEAN NOT NULL,
    first_playable_evidence_id VARCHAR(255),
    stop_requested_at TIMESTAMP WITH TIME ZONE,
    closing_started_at TIMESTAMP WITH TIME ZONE,
    ending_started_at TIMESTAMP WITH TIME ZONE,
    terminal_at TIMESTAMP WITH TIME ZONE NOT NULL,
    recorded_at TIMESTAMP WITH TIME ZONE NOT NULL,
    reconciled_at TIMESTAMP WITH TIME ZONE,
    cleanup_status VARCHAR(16) NOT NULL DEFAULT 'pending',
    cleanup_attempts INTEGER NOT NULL DEFAULT 0,
    cleanup_last_error_class VARCHAR(64),
    cleanup_refs JSONB NOT NULL DEFAULT '{}'::jsonb,
    evidence_refs JSONB NOT NULL DEFAULT '{}'::jsonb,
    received_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT ai_runtime_terminal_outcomes_session_tenant_fk
        FOREIGN KEY (tenant_id, stream_session_id)
        REFERENCES stream_sessions (tenant_id, id),
    CONSTRAINT ai_runtime_terminal_outcomes_one_per_generation
        UNIQUE (tenant_id, stream_session_id, generation),
    CONSTRAINT ai_runtime_terminal_outcomes_record_unique
        UNIQUE (tenant_id, terminal_record_id),
    CONSTRAINT ai_runtime_terminal_outcomes_id_check CHECK (terminal_record_id ~ '^tr:[0-9a-f]{64}$'),
    CONSTRAINT ai_runtime_terminal_outcomes_hash_check CHECK (record_hash ~ '^[0-9a-f]{64}$'),
    CONSTRAINT ai_runtime_terminal_outcomes_matrix_check CHECK (
        (terminal_phase = 'ended' AND failure_class IS NULL AND (
            (reason_code IN ('normal_end', 'merchant_emergency_end', 'entitlement_exhausted') AND business_outcome = 'ENDED')
            OR (reason_code = 'pre_live_cancel' AND business_outcome = 'CANCELED' AND NOT first_ai_broadcast)
        ))
        OR (terminal_phase = 'failed' AND reason_code = 'execution_failed' AND business_outcome = 'FAILED' AND failure_class IN (
            'runtime_lost', 'runtime_error', 'platform_failed', 'media_failed', 'cleanup_failed', 'safety_failed', 'control_lost'
        ))
    ),
    CONSTRAINT ai_runtime_terminal_outcomes_source_check CHECK (source IN ('runtime', 'api_supervisor', 'merchant_command')),
    CONSTRAINT ai_runtime_terminal_outcomes_command_check CHECK (
        (command_id IS NULL) = (actor_id IS NULL)
        AND (source <> 'merchant_command' OR command_id IS NOT NULL)
    ),
    CONSTRAINT ai_runtime_terminal_outcomes_sequence_check CHECK (terminal_sequence >= 0),
    CONSTRAINT ai_runtime_terminal_outcomes_cleanup_check CHECK (
        cleanup_status IN ('pending', 'succeeded', 'retrying', 'failed')
        AND cleanup_attempts BETWEEN 0 AND 1000000
    ),
    CONSTRAINT ai_runtime_terminal_outcomes_json_check CHECK (
        jsonb_typeof(cleanup_refs) = 'object' AND octet_length(cleanup_refs::text) <= 4096
        AND jsonb_typeof(evidence_refs) = 'object' AND octet_length(evidence_refs::text) <= 4096
    )
);

CREATE TABLE ai_runtime_terminal_events (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id),
    stream_session_id UUID NOT NULL,
    generation VARCHAR(255) NOT NULL,
    terminal_record_id VARCHAR(67) NOT NULL,
    kind VARCHAR(32) NOT NULL,
    dedupe_key VARCHAR(200) NOT NULL,
    incoming_record_hash CHAR(64) NOT NULL,
    payload JSONB NOT NULL,
    received_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT ai_runtime_terminal_events_session_tenant_fk
        FOREIGN KEY (tenant_id, stream_session_id)
        REFERENCES stream_sessions (tenant_id, id),
    CONSTRAINT ai_runtime_terminal_events_dedupe
        UNIQUE (tenant_id, stream_session_id, generation, kind, dedupe_key),
    CONSTRAINT ai_runtime_terminal_events_kind_check CHECK (
        kind IN ('conflicting_terminal', 'late_success', 'late_failure', 'cleanup_update')
    ),
    CONSTRAINT ai_runtime_terminal_events_payload_check CHECK (
        jsonb_typeof(payload) = 'object' AND octet_length(payload::text) <= 65536
    )
);

CREATE FUNCTION ai_runtime_terminal_outcomes_guard() RETURNS trigger
LANGUAGE plpgsql
SET search_path = pg_catalog, pg_temp
AS $$
BEGIN
    IF ROW(NEW.id, NEW.tenant_id, NEW.stream_session_id, NEW.generation, NEW.runtime_session_id, NEW.terminal_record_id,
           NEW.record_hash, NEW.terminal_phase, NEW.reason_code, NEW.failure_class, NEW.business_outcome, NEW.source,
           NEW.command_id, NEW.actor_id, NEW.terminal_sequence, NEW.first_ai_broadcast, NEW.first_playable_evidence_id,
           NEW.stop_requested_at, NEW.closing_started_at, NEW.ending_started_at, NEW.terminal_at, NEW.recorded_at,
           NEW.received_at)
       IS DISTINCT FROM
       ROW(OLD.id, OLD.tenant_id, OLD.stream_session_id, OLD.generation, OLD.runtime_session_id, OLD.terminal_record_id,
           OLD.record_hash, OLD.terminal_phase, OLD.reason_code, OLD.failure_class, OLD.business_outcome, OLD.source,
           OLD.command_id, OLD.actor_id, OLD.terminal_sequence, OLD.first_ai_broadcast, OLD.first_playable_evidence_id,
           OLD.stop_requested_at, OLD.closing_started_at, OLD.ending_started_at, OLD.terminal_at, OLD.recorded_at,
           OLD.received_at) THEN
        RAISE EXCEPTION 'terminal outcome core is immutable' USING ERRCODE = 'check_violation';
    END IF;

    -- Cleanup status only advances: pending -> retrying -> succeeded|failed, and
    -- succeeded -> failed (a failure found after ENDED). No reversal, failed is final.
    IF NEW.cleanup_status IS DISTINCT FROM OLD.cleanup_status AND NOT (
           (OLD.cleanup_status = 'pending'  AND NEW.cleanup_status IN ('retrying', 'succeeded', 'failed'))
        OR (OLD.cleanup_status = 'retrying' AND NEW.cleanup_status IN ('succeeded', 'failed'))
        OR (OLD.cleanup_status = 'succeeded' AND NEW.cleanup_status = 'failed')) THEN
        RAISE EXCEPTION 'terminal cleanup status only advances' USING ERRCODE = 'check_violation';
    END IF;
    IF NEW.cleanup_attempts < OLD.cleanup_attempts
       OR (OLD.cleanup_status = 'failed' AND NEW.cleanup_attempts <> OLD.cleanup_attempts) THEN
        RAISE EXCEPTION 'terminal cleanup attempts never decrease' USING ERRCODE = 'check_violation';
    END IF;

    -- The error class is set once; it may change only into the final failed state.
    IF OLD.cleanup_last_error_class IS NOT NULL AND (
           NEW.cleanup_last_error_class IS NULL
        OR (NEW.cleanup_last_error_class <> OLD.cleanup_last_error_class
            AND (NEW.cleanup_status <> 'failed' OR OLD.cleanup_status = 'failed'))) THEN
        RAISE EXCEPTION 'terminal cleanup error class is append-only' USING ERRCODE = 'check_violation';
    END IF;

    -- Reference maps only fill: a non-null value is frozen (last_execution_sequence may only grow).
    IF EXISTS (SELECT 1 FROM jsonb_each(OLD.cleanup_refs) o
                WHERE o.value <> 'null'::jsonb AND NEW.cleanup_refs -> o.key IS DISTINCT FROM o.value) THEN
        RAISE EXCEPTION 'terminal cleanup refs are fill-only' USING ERRCODE = 'check_violation';
    END IF;
    IF EXISTS (SELECT 1 FROM jsonb_each(OLD.evidence_refs) o
                WHERE o.value <> 'null'::jsonb AND o.key <> 'last_execution_sequence'
                  AND NEW.evidence_refs -> o.key IS DISTINCT FROM o.value) THEN
        RAISE EXCEPTION 'terminal evidence refs are fill-only' USING ERRCODE = 'check_violation';
    END IF;
    IF OLD.evidence_refs -> 'last_execution_sequence' IS NOT NULL
       AND OLD.evidence_refs -> 'last_execution_sequence' <> 'null'::jsonb
       AND (NEW.evidence_refs -> 'last_execution_sequence' IS NULL
            OR NEW.evidence_refs -> 'last_execution_sequence' = 'null'::jsonb
            OR (NEW.evidence_refs ->> 'last_execution_sequence')::bigint < (OLD.evidence_refs ->> 'last_execution_sequence')::bigint) THEN
        RAISE EXCEPTION 'terminal last_execution_sequence only grows' USING ERRCODE = 'check_violation';
    END IF;

    IF OLD.reconciled_at IS NOT NULL AND NEW.reconciled_at IS DISTINCT FROM OLD.reconciled_at THEN
        RAISE EXCEPTION 'terminal reconciliation is write-once' USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER trg_ai_runtime_terminal_outcomes_guard
BEFORE UPDATE ON ai_runtime_terminal_outcomes
FOR EACH ROW EXECUTE FUNCTION ai_runtime_terminal_outcomes_guard();

CREATE TRIGGER trg_ai_runtime_terminal_outcomes_updated_at
BEFORE UPDATE ON ai_runtime_terminal_outcomes
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE FUNCTION ai_runtime_terminal_events_append_only() RETURNS trigger
LANGUAGE plpgsql
SET search_path = pg_catalog, pg_temp
AS $$
BEGIN
    RAISE EXCEPTION 'terminal events are append-only' USING ERRCODE = 'check_violation';
END;
$$;

CREATE TRIGGER trg_ai_runtime_terminal_events_append_only
BEFORE UPDATE ON ai_runtime_terminal_events
FOR EACH ROW EXECUTE FUNCTION ai_runtime_terminal_events_append_only();

-- Narrow lookup of the AUTHORITATIVE binding for one runtime session id. The
-- writer calls it inside its transaction and takes the tenant from the result,
-- never from the request body. It returns only the binding of that single key,
-- and FOR SHARE keeps a concurrent restart (which UPDATEs the mapping) from
-- committing between the generation check and the terminal insert. It runs as
-- the owner (who reads ai_runtime_sessions past its non-forced RLS) so the
-- application role needs no UPDATE privilege on the mapping.
CREATE FUNCTION ai_runtime_terminal_bind(p_runtime_session_id TEXT, p_generation TEXT)
RETURNS TABLE (bound_tenant_id UUID, bound_session_id UUID, generation_match BOOLEAN)
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $$
BEGIN
    RETURN QUERY
    SELECT s.tenant_id, s.stream_session_id, (s.metadata ->> 'execution_generation') IS NOT DISTINCT FROM p_generation
      FROM public.ai_runtime_sessions s
     WHERE s.runtime_session_id = p_runtime_session_id
       FOR SHARE OF s;
END;
$$;

REVOKE ALL ON FUNCTION ai_runtime_terminal_bind(TEXT, TEXT) FROM PUBLIC;

ALTER TABLE ai_runtime_terminal_outcomes ENABLE ROW LEVEL SECURITY;
ALTER TABLE ai_runtime_terminal_outcomes FORCE ROW LEVEL SECURITY;
ALTER TABLE ai_runtime_terminal_events ENABLE ROW LEVEL SECURITY;
ALTER TABLE ai_runtime_terminal_events FORCE ROW LEVEL SECURITY;

-- No DELETE policy: evidence is never deleted through the application role.
CREATE POLICY ai_runtime_terminal_outcomes_select ON ai_runtime_terminal_outcomes FOR SELECT
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);
CREATE POLICY ai_runtime_terminal_outcomes_insert ON ai_runtime_terminal_outcomes FOR INSERT
    WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);
CREATE POLICY ai_runtime_terminal_outcomes_update ON ai_runtime_terminal_outcomes FOR UPDATE
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

CREATE POLICY ai_runtime_terminal_events_select ON ai_runtime_terminal_events FOR SELECT
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);
CREATE POLICY ai_runtime_terminal_events_insert ON ai_runtime_terminal_events FOR INSERT
    WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

COMMENT ON TABLE ai_runtime_terminal_outcomes IS
    'C-TERMINAL-001 durable terminal outcome: at most one per (tenant, business session, generation); core immutable, cleanup monotonic.';
COMMENT ON TABLE ai_runtime_terminal_events IS
    'Append-only audit of rejected, late and cleanup terminal evidence. See docs/runbooks/terminal-outcomes.md.';
