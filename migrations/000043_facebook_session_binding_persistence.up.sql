-- Facebook sessions are created only through a tenant-scoped, verified Page
-- connection. The trigger is a database backstop for the stream-service
-- transaction and prevents a direct write from producing a mismatched binding.

ALTER TABLE stream_sessions
    ADD CONSTRAINT stream_sessions_platform_connection_tenant_fk
        FOREIGN KEY (tenant_id, platform_connection_id)
        REFERENCES platform_connections (tenant_id, id) ON DELETE RESTRICT;

ALTER TABLE stream_sessions
    ADD CONSTRAINT stream_sessions_facebook_connection_required
        CHECK (
            platform <> 'facebook'
            OR (platform_connection_id IS NOT NULL AND length(btrim(platform_account_id)) > 0)
        );

CREATE OR REPLACE FUNCTION enforce_facebook_stream_session_binding()
RETURNS TRIGGER
LANGUAGE plpgsql
AS $$
DECLARE
    connection_platform VARCHAR(50);
    connection_page_id VARCHAR(255);
    connection_status VARCHAR(50);
    connection_expires_at TIMESTAMP WITH TIME ZONE;
BEGIN
    IF NEW.platform <> 'facebook' THEN
        RETURN NEW;
    END IF;

    -- An edit that leaves the binding identity untouched must not revalidate a
    -- connection that has since expired or been revoked. It cannot restore
    -- connection authority or readiness either: those are checked at use time.
    IF TG_OP = 'UPDATE'
        AND NEW.tenant_id IS NOT DISTINCT FROM OLD.tenant_id
        AND NEW.platform IS NOT DISTINCT FROM OLD.platform
        AND NEW.platform_account_id IS NOT DISTINCT FROM OLD.platform_account_id
        AND NEW.platform_connection_id IS NOT DISTINCT FROM OLD.platform_connection_id THEN
        RETURN NEW;
    END IF;

    IF NEW.platform_connection_id IS NULL OR length(btrim(NEW.platform_account_id)) = 0 THEN
        RAISE EXCEPTION 'Facebook stream sessions require a Page connection'
            USING ERRCODE = '23514', CONSTRAINT = 'stream_sessions_facebook_connection_required';
    END IF;

    SELECT platform, external_account_id, status, token_expires_at
    INTO connection_platform, connection_page_id, connection_status, connection_expires_at
    FROM platform_connections
    WHERE tenant_id = NEW.tenant_id AND id = NEW.platform_connection_id
    FOR UPDATE;

    IF NOT FOUND
        OR connection_platform <> 'facebook'
        OR connection_page_id <> NEW.platform_account_id
        OR connection_status <> 'active'
        OR (connection_expires_at IS NOT NULL AND connection_expires_at <= CURRENT_TIMESTAMP) THEN
        RAISE EXCEPTION 'Facebook stream session connection/Page binding is not permitted'
            USING ERRCODE = '23514', CONSTRAINT = 'stream_sessions_facebook_connection_required';
    END IF;

    RETURN NEW;
END;
$$;

CREATE TRIGGER trg_stream_sessions_facebook_binding
BEFORE INSERT OR UPDATE OF tenant_id, platform, platform_account_id, platform_connection_id ON stream_sessions
FOR EACH ROW EXECUTE FUNCTION enforce_facebook_stream_session_binding();

COMMENT ON COLUMN stream_sessions.platform_connection_id IS
    'Tenant-scoped verified platform connection. Facebook session creation persists this value with its verified Page identity.';
