-- One authoritative credential per seller in a workspace. Shop connections keep
-- authorization membership, identity and display metadata, never token copies.
CREATE TABLE tiktok_shop_seller_grants (
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    seller_open_id TEXT NOT NULL CHECK (length(btrim(seller_open_id)) > 0),
    access_token_ciphertext BYTEA NOT NULL,
    refresh_token_ciphertext BYTEA NOT NULL,
    credential_key_id VARCHAR(64) NOT NULL,
    token_expires_at TIMESTAMPTZ NOT NULL,
    refresh_expires_at TIMESTAMPTZ NOT NULL,
    scopes TEXT NOT NULL DEFAULT '',
    authorized_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (tenant_id, seller_open_id)
);

ALTER TABLE platform_connections ADD COLUMN tiktok_shop_seller_id TEXT,
    ADD CONSTRAINT platform_connections_shop_grant_fk
        FOREIGN KEY (tenant_id, tiktok_shop_seller_id)
        REFERENCES tiktok_shop_seller_grants(tenant_id, seller_open_id),
    ADD CONSTRAINT platform_connections_shop_grant_platform_check
        CHECK (tiktok_shop_seller_id IS NULL OR platform = 'tiktok_shop');

CREATE INDEX idx_platform_connections_shop_grant
    ON platform_connections(tenant_id, tiktok_shop_seller_id)
    WHERE tiktok_shop_seller_id IS NOT NULL;

-- Legacy encrypted tokens are bound to each shop's AAD and cannot be moved by
-- SQL into a seller grant. Require fresh seller authorization rather than guess
-- which rotated token is current. Retain ciphertext for a controlled rollback.
UPDATE platform_connections SET status='expired'
WHERE platform='tiktok_shop' AND status='active';
