DROP INDEX IF EXISTS idx_platform_connections_legacy_plaintext_credentials;

ALTER TABLE platform_connections
    DROP CONSTRAINT IF EXISTS platform_connections_ciphertext_key_check,
    DROP CONSTRAINT IF EXISTS platform_connections_credential_version_check,
    DROP COLUMN IF EXISTS credential_version,
    DROP COLUMN IF EXISTS credential_key_id,
    DROP COLUMN IF EXISTS refresh_token_ciphertext,
    DROP COLUMN IF EXISTS access_token_ciphertext;
