-- Durable TTS voice provisioning saga. Reference WAV bytes are intentionally
-- excluded: the upstream clone API is not idempotent and exposes no tenant
-- profile-list/correlation endpoint, so an ambiguous clone must never replay.

CREATE TABLE ai_tts_voice_profile_operations (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL,
    profile_id UUID NOT NULL,
    operation_type VARCHAR(32) NOT NULL DEFAULT 'create_profile',
    state VARCHAR(32) NOT NULL DEFAULT 'pending',
    provider_request_key CHAR(64) NOT NULL,
    provider_profile_id VARCHAR(256),
    attempt_count INTEGER NOT NULL DEFAULT 0,
    next_attempt_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    lease_owner VARCHAR(128),
    lease_token UUID,
    lease_expires_at TIMESTAMP WITH TIME ZONE,
    last_error_code VARCHAR(64),
    last_attempt_at TIMESTAMP WITH TIME ZONE,
    completed_at TIMESTAMP WITH TIME ZONE,
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT ai_tts_voice_profile_operations_profile_fk
        FOREIGN KEY (tenant_id, profile_id)
        REFERENCES ai_tts_voice_profiles (tenant_id, id) ON DELETE CASCADE,
    CONSTRAINT ai_tts_voice_profile_operations_profile_unique
        UNIQUE (tenant_id, profile_id, operation_type),
    CONSTRAINT ai_tts_voice_profile_operations_type_check
        CHECK (operation_type = 'create_profile'),
    CONSTRAINT ai_tts_voice_profile_operations_state_check
        CHECK (state IN ('pending', 'leased', 'retry_wait', 'operator_review', 'completed', 'failed')),
    CONSTRAINT ai_tts_voice_profile_operations_request_key_check
        CHECK (provider_request_key ~ '^[0-9a-f]{64}$'),
    CONSTRAINT ai_tts_voice_profile_operations_attempt_check
        CHECK (attempt_count >= 0),
    CONSTRAINT ai_tts_voice_profile_operations_error_code_check
        CHECK (last_error_code IS NULL OR last_error_code ~ '^[a-z0-9_.-]{1,64}$'),
    CONSTRAINT ai_tts_voice_profile_operations_lease_check CHECK (
        (state = 'leased' AND lease_owner IS NOT NULL AND lease_token IS NOT NULL AND lease_expires_at IS NOT NULL)
        OR (state <> 'leased' AND lease_owner IS NULL AND lease_token IS NULL AND lease_expires_at IS NULL)
    ),
    CONSTRAINT ai_tts_voice_profile_operations_completed_check CHECK (
        (state = 'completed' AND completed_at IS NOT NULL)
        OR (state <> 'completed' AND completed_at IS NULL)
    )
);

-- Existing provisioning rows predate the lease-before-send invariant. Preset
-- seeding is contractually idempotent and may retry; cloned outcomes are
-- unknowable and go directly to operator review. The customer-owned profile
-- remains provisioning and continues holding quota.
INSERT INTO ai_tts_voice_profile_operations (
    tenant_id, profile_id, state, provider_request_key, last_error_code,
    next_attempt_at, created_at, updated_at
)
SELECT tenant_id, id,
       CASE WHEN profile_kind = 'preset' THEN 'retry_wait' ELSE 'operator_review' END,
       md5(tenant_id::text || ':' || id::text || ':' || request_hash) ||
       md5(request_hash || ':' || id::text || ':' || tenant_id::text),
       CASE WHEN profile_kind = 'preset' THEN 'legacy_preset_retry' ELSE 'legacy_outcome_unknown' END,
       updated_at, created_at, CURRENT_TIMESTAMP
FROM ai_tts_voice_profiles
WHERE status = 'provisioning'
ON CONFLICT (tenant_id, profile_id, operation_type) DO NOTHING;

-- Non-provisioning legacy rows are already definitive and exist only for an
-- auditable one-to-one history.
INSERT INTO ai_tts_voice_profile_operations (
    tenant_id, profile_id, state, provider_request_key, provider_profile_id,
    attempt_count, next_attempt_at, completed_at, created_at, updated_at
)
SELECT tenant_id, id,
       CASE WHEN status IN ('active', 'deleted') THEN 'completed' ELSE 'failed' END,
       md5(tenant_id::text || ':' || id::text || ':' || request_hash) ||
       md5(request_hash || ':' || id::text || ':' || tenant_id::text),
       provider_profile_id, 1, updated_at,
       CASE WHEN status IN ('active', 'deleted') THEN updated_at ELSE NULL END,
       created_at, CURRENT_TIMESTAMP
FROM ai_tts_voice_profiles
WHERE status <> 'provisioning'
ON CONFLICT (tenant_id, profile_id, operation_type) DO NOTHING;

CREATE INDEX idx_ai_tts_voice_profile_operations_due
    ON ai_tts_voice_profile_operations (next_attempt_at, created_at)
    WHERE state IN ('pending', 'retry_wait');

CREATE INDEX idx_ai_tts_voice_profile_operations_expired_lease
    ON ai_tts_voice_profile_operations (lease_expires_at)
    WHERE state = 'leased';

CREATE INDEX idx_ai_tts_voice_profile_operations_operator_review
    ON ai_tts_voice_profile_operations (updated_at DESC)
    WHERE state = 'operator_review';

CREATE TRIGGER trg_ai_tts_voice_profile_operations_updated_at
BEFORE UPDATE ON ai_tts_voice_profile_operations
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

ALTER TABLE ai_tts_voice_profile_operations ENABLE ROW LEVEL SECURITY;

CREATE POLICY ai_tts_voice_profile_operations_tenant_isolation
    ON ai_tts_voice_profile_operations
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

COMMENT ON TABLE ai_tts_voice_profile_operations IS
    'Lease-based TTS profile provisioning saga; never stores reference voice audio.';
