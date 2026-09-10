-- Provider OAuth credentials and manual broadcast secrets are encrypted by
-- platform-connector-service before they reach PostgreSQL. Existing plaintext
-- columns remain temporarily readable for rolling migration; all new writes
-- set them to NULL and populate the authenticated ciphertext columns.

ALTER TABLE platform_connections
    ADD COLUMN access_token_ciphertext BYTEA,
    ADD COLUMN refresh_token_ciphertext BYTEA,
    ADD COLUMN credential_key_id VARCHAR(64),
    ADD COLUMN credential_version SMALLINT NOT NULL DEFAULT 1;

ALTER TABLE platform_connections
    ADD CONSTRAINT platform_connections_credential_version_check
    CHECK (credential_version = 1),
    ADD CONSTRAINT platform_connections_ciphertext_key_check
    CHECK (
        (
            access_token_ciphertext IS NULL
            AND refresh_token_ciphertext IS NULL
            AND credential_key_id IS NULL
        )
        OR credential_key_id IS NOT NULL
    );

CREATE INDEX idx_platform_connections_legacy_plaintext_credentials
    ON platform_connections (tenant_id, updated_at)
    WHERE access_token IS NOT NULL OR refresh_token IS NOT NULL;

COMMENT ON COLUMN platform_connections.credential_key_id IS
    'Server-side AES-256-GCM key identifier; key material is held only in the secret store.';
