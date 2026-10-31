SET LOCAL lock_timeout = '5s';
-- golang-migrate marks a version dirty before it runs down SQL, so this never refuses: when a merchant already saved a
-- pronunciation the column and its CHECK are kept (rerun 000096 up to be consistent); otherwise the column is dropped.
DO $mig$
BEGIN
    IF EXISTS (SELECT 1 FROM product_catalog_items WHERE brand_pronunciation IS NOT NULL) THEN
        RAISE NOTICE 'brand_pronunciation rollback preserved merchant data and the column';
        RETURN;
    END IF;
    ALTER TABLE product_catalog_items DROP COLUMN IF EXISTS brand_pronunciation;
END $mig$;
