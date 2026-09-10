-- Tenant-owned voice-profile mappings for the external AI TTS provider.
--
-- Reference WAV bytes and provider voice payloads are never persisted in
-- Livento. Only the opaque provider profile identifier is retained and it is
-- never serialized through customer-facing domain models.

CREATE TABLE ai_tts_voice_profiles (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    provider VARCHAR(32) NOT NULL DEFAULT 'ai-runtime-v1',
    provider_profile_id VARCHAR(256),
    profile_kind VARCHAR(16) NOT NULL,
    display_name VARCHAR(128) NOT NULL,
    style VARCHAR(64) NOT NULL DEFAULT 'natural',
    status VARCHAR(24) NOT NULL DEFAULT 'provisioning',
    idempotency_key VARCHAR(512) NOT NULL,
    request_hash CHAR(64) NOT NULL,
    created_by VARCHAR(255) NOT NULL,
    deleted_at TIMESTAMP WITH TIME ZONE,
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT ai_tts_voice_profiles_tenant_id_unique UNIQUE (tenant_id, id),
    CONSTRAINT ai_tts_voice_profiles_idempotency_unique
        UNIQUE (tenant_id, idempotency_key),
    CONSTRAINT ai_tts_voice_profiles_provider_check
        CHECK (provider = 'ai-runtime-v1'),
    CONSTRAINT ai_tts_voice_profiles_kind_check
        CHECK (profile_kind IN ('preset', 'cloned')),
    CONSTRAINT ai_tts_voice_profiles_status_check
        CHECK (status IN ('provisioning', 'active', 'failed', 'deleted')),
    CONSTRAINT ai_tts_voice_profiles_provider_id_state_check CHECK (
        (status = 'active' AND provider_profile_id IS NOT NULL AND deleted_at IS NULL)
        OR (status = 'deleted' AND provider_profile_id IS NOT NULL AND deleted_at IS NOT NULL)
        OR (status IN ('provisioning', 'failed') AND provider_profile_id IS NULL AND deleted_at IS NULL)
    ),
    CONSTRAINT ai_tts_voice_profiles_request_hash_check
        CHECK (request_hash ~ '^[0-9a-f]{64}$')
);

CREATE UNIQUE INDEX idx_ai_tts_voice_profiles_provider_profile
    ON ai_tts_voice_profiles (tenant_id, provider, provider_profile_id)
    WHERE provider_profile_id IS NOT NULL;

CREATE INDEX idx_ai_tts_voice_profiles_tenant_active
    ON ai_tts_voice_profiles (tenant_id, created_at DESC)
    WHERE status = 'active' AND deleted_at IS NULL;

CREATE TRIGGER trg_ai_tts_voice_profiles_updated_at
BEFORE UPDATE ON ai_tts_voice_profiles
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

ALTER TABLE ai_tts_voice_profiles ENABLE ROW LEVEL SECURITY;

CREATE POLICY ai_tts_voice_profiles_tenant_isolation ON ai_tts_voice_profiles
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);
