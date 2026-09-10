-- Tenant-scoped encrypted RTMP destinations for LiveKit egress.
-- Plaintext ingest URLs and stream keys never reach PostgreSQL.

CREATE TABLE platform_broadcast_destinations (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    platform VARCHAR(50) NOT NULL,
    name VARCHAR(120) NOT NULL,
    status VARCHAR(20) NOT NULL DEFAULT 'active',
    destination_ciphertext BYTEA NOT NULL,
    credential_key_id VARCHAR(64) NOT NULL,
    credential_version SMALLINT NOT NULL DEFAULT 1,
    redacted_url TEXT NOT NULL,
    created_by VARCHAR(255) NOT NULL,
    created_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    deleted_at TIMESTAMP WITH TIME ZONE,
    CONSTRAINT platform_broadcast_destinations_platform_check
        CHECK (platform ~ '^[a-z][a-z0-9_]{1,49}$'),
    CONSTRAINT platform_broadcast_destinations_status_check
        CHECK (status IN ('active', 'disabled')),
    CONSTRAINT platform_broadcast_destinations_version_check
        CHECK (credential_version = 1),
    CONSTRAINT platform_broadcast_destinations_name_unique
        UNIQUE (tenant_id, platform, name)
);

CREATE INDEX idx_platform_broadcast_destinations_tenant_status
    ON platform_broadcast_destinations (tenant_id, status, updated_at DESC)
    WHERE deleted_at IS NULL;

CREATE TRIGGER trg_platform_broadcast_destinations_updated_at
BEFORE UPDATE ON platform_broadcast_destinations
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

ALTER TABLE platform_broadcast_destinations ENABLE ROW LEVEL SECURITY;

CREATE POLICY platform_broadcast_destinations_tenant_isolation
    ON platform_broadcast_destinations
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

COMMENT ON COLUMN platform_broadcast_destinations.destination_ciphertext IS
    'AES-256-GCM ciphertext containing the complete provider ingest URL and stream key.';
