-- Shared credentials cannot be decrypted and copied to shop AAD by SQL.
-- Rollback therefore requires reconnecting Shop accounts on the older binary.
UPDATE platform_connections SET status='expired'
WHERE tiktok_shop_seller_id IS NOT NULL AND status='active';
ALTER TABLE platform_connections
    DROP CONSTRAINT platform_connections_shop_grant_fk,
    DROP CONSTRAINT platform_connections_shop_grant_platform_check,
    DROP COLUMN tiktok_shop_seller_id;
DROP TABLE tiktok_shop_seller_grants;
