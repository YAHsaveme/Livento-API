DROP TABLE IF EXISTS platform_comment_inbox;

ALTER TABLE platform_connections
    DROP CONSTRAINT IF EXISTS platform_connections_tenant_id_unique;
