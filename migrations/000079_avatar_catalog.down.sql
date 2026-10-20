DO $rollback$
BEGIN
    IF EXISTS (SELECT 1 FROM ai_host_configs WHERE avatar_catalog_id IS NOT NULL) THEN
        RAISE EXCEPTION 'cannot remove avatar_catalog while ai_host_configs reference catalog rows';
    END IF;
    IF EXISTS (SELECT 1 FROM avatar_catalog WHERE owner_tenant_id IS NOT NULL) THEN
        RAISE EXCEPTION 'cannot remove avatar_catalog while workspaces own private avatars in it';
    END IF;
    -- Operators add and edit platform avatars without a deployment; never drop that data silently.
    IF EXISTS (SELECT 1 FROM avatar_catalog WHERE slug NOT IN ('nhat-anh', 'nu-mac-dinh') OR updated_at <> created_at) THEN
        RAISE EXCEPTION 'cannot remove avatar_catalog: it holds operator-added or edited avatars';
    END IF;
END $rollback$;

DROP INDEX idx_ai_host_configs_avatar_catalog_id;
ALTER TABLE ai_host_configs DROP COLUMN avatar_catalog_id;
DROP TABLE avatar_catalog;
