SET LOCAL lock_timeout = '5s';
-- golang-migrate marks the version dirty before running down SQL, so this never refuses: tables that hold orders (money
-- and customer files were involved) are kept; rerun 000106 up to be consistent. An unused install drops cleanly.
DO $mig$
DECLARE has_rows boolean;
BEGIN
    IF to_regclass('media_orders') IS NOT NULL THEN
        EXECUTE 'SELECT EXISTS (SELECT 1 FROM media_orders) OR EXISTS (SELECT 1 FROM media_order_events)' INTO has_rows;
        IF has_rows THEN
            RAISE NOTICE 'media orders rollback kept the tables because orders exist';
            RETURN;
        END IF;
    END IF;
    DROP TABLE IF EXISTS media_order_fix_requests;
    DROP TABLE IF EXISTS media_order_files;
    DROP TABLE IF EXISTS media_order_events;
    DROP FUNCTION IF EXISTS media_order_events_append_only();
    DROP TABLE IF EXISTS media_orders;
END $mig$;
