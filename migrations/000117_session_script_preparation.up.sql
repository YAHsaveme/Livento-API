-- Script preparation pointers per stream session, independent of ai_runtime_sessions. Until now the ai-connector
-- script pointers (merchant_preparation, merchant_generation, merchant_generation_budget,
-- merchant_part_generation_budget) lived in ai_runtime_sessions.metadata, so they could only be written once the avatar
-- runtime row existed. Additive only: one new table; ai_runtime_sessions is untouched and its old keys are not removed
-- (ai-connector-service copies them here on first read of a session that predates this table).
--
-- Written and read only by ai-connector-service. Every statement filters by tenant_id explicitly; RLS is ENABLE (not
-- FORCE) like 000015/000081/000097, so the owning service role (as for ai_runtime_sessions) is not filtered while a
-- tenant-scoped, non-owner role sees only rows of app.current_tenant.
-- Re-runnable: the down migration keeps the table when it has rows, so this file must apply over it.
SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS session_script_preparation (
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    session_id UUID NOT NULL,
    state JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (tenant_id, session_id),
    CONSTRAINT session_script_preparation_session_fk FOREIGN KEY (tenant_id, session_id)
        REFERENCES stream_sessions (tenant_id, id) ON DELETE CASCADE,
    CONSTRAINT session_script_preparation_state_object CHECK (jsonb_typeof(state) = 'object')
);

-- Trigger and policy are created only when absent, so this file also applies over a table kept by the down migration.
DO $mig$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgrelid = 'public.session_script_preparation'::regclass
                   AND tgname = 'trg_session_script_preparation_updated_at' AND NOT tgisinternal) THEN
        CREATE TRIGGER trg_session_script_preparation_updated_at
        BEFORE UPDATE ON session_script_preparation
        FOR EACH ROW EXECUTE FUNCTION set_updated_at();
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_policy WHERE polrelid = 'public.session_script_preparation'::regclass
                   AND polname = 'session_script_preparation_tenant_isolation') THEN
        CREATE POLICY session_script_preparation_tenant_isolation ON session_script_preparation
            USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid)
            WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);
    END IF;
END $mig$;

ALTER TABLE session_script_preparation ENABLE ROW LEVEL SECURITY;

REVOKE ALL ON session_script_preparation FROM PUBLIC;
