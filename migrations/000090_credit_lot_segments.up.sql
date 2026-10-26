-- Additive and repeatable. Never infer historical time ranges or change balances.
ALTER TABLE live_credit_lot_sessions ADD COLUMN IF NOT EXISTS segment_tracking BOOLEAN NOT NULL DEFAULT FALSE;
CREATE TABLE IF NOT EXISTS live_credit_lot_allocation_segments (
    tenant_id UUID NOT NULL REFERENCES tenants(id),
    business_session_id TEXT NOT NULL,
    runtime_session_id TEXT NOT NULL,
    generation TEXT NOT NULL,
    lot_id UUID NOT NULL REFERENCES live_credit_lots(id),
    start_at TIMESTAMPTZ NOT NULL,
    end_at TIMESTAMPTZ NOT NULL,
    amount_ms BIGINT NOT NULL CHECK (amount_ms > 0),
    CHECK (end_at > start_at),
    CHECK (extract(epoch FROM end_at - start_at) * 1000 = amount_ms),
    PRIMARY KEY (tenant_id, business_session_id, runtime_session_id, generation, start_at),
    FOREIGN KEY (tenant_id, business_session_id, runtime_session_id, generation)
        REFERENCES live_credit_lot_sessions(tenant_id, business_session_id, runtime_session_id, generation)
);
ALTER TABLE live_credit_lot_allocation_segments ENABLE ROW LEVEL SECURITY;
ALTER TABLE live_credit_lot_allocation_segments FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON live_credit_lot_allocation_segments;
CREATE POLICY tenant_isolation ON live_credit_lot_allocation_segments
    USING (tenant_id = current_setting('app.current_tenant', true)::uuid);
-- Existing sessions remain explicitly untracked, even after an up/down/up cycle.
-- Their per-lot aggregates cannot safely be backfilled into invented time ranges.
-- Grant SELECT, INSERT, DELETE to the usage role as documented in the runbook.
