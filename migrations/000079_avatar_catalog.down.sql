DO $rollback$
BEGIN
    IF EXISTS (SELECT 1 FROM ai_host_configs WHERE avatar_catalog_id IS NOT NULL) THEN
        RAISE EXCEPTION 'cannot remove avatar_catalog while ai_host_configs reference catalog rows';
    END IF;
END $rollback$;

DROP INDEX idx_ai_host_configs_avatar_catalog_id;
ALTER TABLE ai_host_configs DROP COLUMN avatar_catalog_id;
DO $revoke$
BEGIN
    EXECUTE format('REVOKE SELECT ON TABLE public.avatar_catalog FROM %I', current_user);
END $revoke$;
DROP TABLE avatar_catalog;
