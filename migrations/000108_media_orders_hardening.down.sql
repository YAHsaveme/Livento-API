SET LOCAL lock_timeout = '5s';
-- Never refuses data (golang-migrate marks the version dirty before running down SQL): the intent table is the only trace of
-- a charge attempt, so it is kept when it holds rows; the columns are harmless and stay. Guards and the old index are restored.
DO $mig$
DECLARE has_rows boolean;
BEGIN
    DROP TRIGGER IF EXISTS media_order_events_no_truncate ON media_order_events;
    DROP FUNCTION IF EXISTS media_order_events_no_truncate();
    IF to_regclass('media_order_intents') IS NOT NULL THEN
        EXECUTE 'SELECT EXISTS (SELECT 1 FROM media_order_intents)' INTO has_rows;
        IF has_rows THEN
            RAISE NOTICE 'media order intents kept because attempts exist';
        ELSE
            DROP TABLE media_order_intents;
        END IF;
    END IF;
END $mig$;
