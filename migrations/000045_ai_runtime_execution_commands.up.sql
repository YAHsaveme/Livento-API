-- P0-FB-016 / C-RESCUE-CMD-001: durable authority for rescue command outcomes.
-- The Runtime keeps outcomes only in hot session state (deleted on stop), so a
-- retry after a lost response or a Runtime teardown is answered from here.
-- A row is claimed before the Runtime call (status NULL = pending) and its
-- outcome is recorded exactly once.

CREATE TABLE ai_runtime_execution_commands (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    stream_session_id UUID NOT NULL,
    generation VARCHAR(255) NOT NULL,
    runtime_session_id VARCHAR(255) NOT NULL,
    command_id VARCHAR(255) NOT NULL,
    command VARCHAR(32) NOT NULL,
    actor_id VARCHAR(255) NOT NULL,
    requested_at TIMESTAMP WITH TIME ZONE NOT NULL,
    status VARCHAR(16),
    reason_code VARCHAR(64),
    effect VARCHAR(64),
    held BOOLEAN,
    sequence BIGINT,
    outcome JSONB,
    runtime_replayed BOOLEAN NOT NULL DEFAULT FALSE,
    replay_count INTEGER NOT NULL DEFAULT 0,
    received_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    result_at TIMESTAMP WITH TIME ZONE,
    updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT ai_runtime_execution_commands_session_tenant_fk
        FOREIGN KEY (tenant_id, stream_session_id)
        REFERENCES stream_sessions (tenant_id, id) ON DELETE CASCADE,
    CONSTRAINT ai_runtime_execution_commands_unique
        UNIQUE (tenant_id, stream_session_id, generation, command_id),
    CONSTRAINT ai_runtime_execution_commands_command_check CHECK (
        command IN ('hold', 'resume', 'interrupt', 'end', 'emergency_end')
    ),
    CONSTRAINT ai_runtime_execution_commands_status_check CHECK (
        status IS NULL OR status IN ('applied', 'rejected')
    ),
    CONSTRAINT ai_runtime_execution_commands_effect_check CHECK (
        (status = 'applied') = (effect IS NOT NULL)
    ),
    CONSTRAINT ai_runtime_execution_commands_outcome_check CHECK (
        (status IS NULL) = (outcome IS NULL)
    ),
    CONSTRAINT ai_runtime_execution_commands_replay_count_check CHECK (replay_count >= 0)
);

CREATE INDEX idx_ai_runtime_execution_commands_applied_terminal
    ON ai_runtime_execution_commands (tenant_id, stream_session_id, generation, result_at DESC)
    WHERE status = 'applied' AND command IN ('end', 'emergency_end');

CREATE TRIGGER trg_ai_runtime_execution_commands_updated_at
BEFORE UPDATE ON ai_runtime_execution_commands
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

ALTER TABLE ai_runtime_execution_commands ENABLE ROW LEVEL SECURITY;

CREATE POLICY ai_runtime_execution_commands_tenant_isolation ON ai_runtime_execution_commands
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

COMMENT ON TABLE ai_runtime_execution_commands IS
    'C-RESCUE-CMD-001 durable rescue command record: one row per (tenant, business session, generation, command_id) with the verbatim Runtime outcome.';
