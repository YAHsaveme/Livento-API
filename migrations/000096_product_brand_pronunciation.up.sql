SET LOCAL lock_timeout = '5s';
-- How the brand is spoken (brand "Livento" -> "Lai-ven-to"), so the spoken script and TTS never misread it.
-- Additive and nullable: old rows and old clients keep NULL. A pronunciation only exists next to a brand.
-- Reapplying after the evidence-preserving down is supported.
ALTER TABLE product_catalog_items ADD COLUMN IF NOT EXISTS brand_pronunciation varchar(120);
DO $mig$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conname = 'product_catalog_items_brand_pronunciation_check'
          AND conrelid = 'product_catalog_items'::regclass
    ) THEN
        ALTER TABLE product_catalog_items
            ADD CONSTRAINT product_catalog_items_brand_pronunciation_check
            CHECK (brand_pronunciation IS NULL OR (
                char_length(brand_pronunciation) BETWEEN 1 AND 120
                AND brand IS NOT NULL AND btrim(brand) <> ''
            ));
    END IF;
END $mig$;
