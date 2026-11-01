SET LOCAL lock_timeout = '5s';
-- golang-migrate marks a version dirty before it runs down SQL, so this never refuses: when a merchant already saved a
-- pronunciation the column and its CHECK are kept (rerun 000096 up to be consistent); otherwise the column is dropped.
-- The ACCESS EXCLUSIVE lock (what DROP COLUMN needs) is taken up front and held until commit, so no pronunciation can
-- be saved between the check and the DROP, and there is no lock upgrade that could deadlock with a product update
-- holding ROW SHARE. Rerunning after a successful rollback is a no-op (the column is checked first).
DO $mig$
DECLARE
    has_data boolean;
BEGIN
    LOCK TABLE product_catalog_items IN ACCESS EXCLUSIVE MODE;
    IF NOT EXISTS (
        SELECT 1 FROM pg_attribute
        WHERE attrelid = 'product_catalog_items'::regclass
          AND attname = 'brand_pronunciation'
          AND NOT attisdropped
    ) THEN
        RETURN;
    END IF;
    EXECUTE 'SELECT EXISTS (SELECT 1 FROM product_catalog_items WHERE brand_pronunciation IS NOT NULL)' INTO has_data;
    IF has_data THEN
        RAISE NOTICE 'brand_pronunciation rollback preserved merchant data and the column';
        RETURN;
    END IF;
    EXECUTE 'ALTER TABLE product_catalog_items DROP COLUMN brand_pronunciation';
END $mig$;
