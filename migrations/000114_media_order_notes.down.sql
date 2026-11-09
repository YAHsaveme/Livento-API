SET LOCAL lock_timeout = '5s';
-- Never destroys notes: a table that holds notes is kept (rerun 000114 up to be consistent). An unused install drops cleanly.
DO $mig$
BEGIN
    IF to_regclass('media_order_notes') IS NOT NULL THEN
        IF EXISTS (SELECT 1 FROM media_order_notes) THEN
            RAISE NOTICE 'media order notes rollback kept the table because notes exist';
            RETURN;
        END IF;
        DROP TABLE media_order_notes;
    END IF;
    DROP FUNCTION IF EXISTS media_order_notes_append_only();
END $mig$;
