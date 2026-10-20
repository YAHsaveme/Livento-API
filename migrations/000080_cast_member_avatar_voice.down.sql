DO $rollback$
BEGIN
    IF EXISTS (SELECT 1 FROM stream_session_cast_members WHERE avatar_catalog_id IS NOT NULL OR voice_id IS NOT NULL) THEN
        RAISE EXCEPTION 'cannot drop per-session avatar/voice while cast members carry them';
    END IF;
END $rollback$;

DROP INDEX idx_stream_session_cast_members_avatar_catalog_id;
ALTER TABLE stream_session_cast_members
    DROP CONSTRAINT stream_session_cast_members_voice_check,
    DROP COLUMN voice_id,
    DROP COLUMN avatar_catalog_id;
