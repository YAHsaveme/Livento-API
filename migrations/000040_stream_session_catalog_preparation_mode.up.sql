-- Raw catalog preparation may be used only by sessions positively classified
-- as legacy. Existing sessions retain legacy behavior; every subsequently
-- created stream session is governed by the P0 merchant-preparation boundary.
ALTER TABLE stream_sessions
    ADD COLUMN catalog_preparation_mode VARCHAR(32);

UPDATE stream_sessions
SET catalog_preparation_mode = 'legacy'
WHERE catalog_preparation_mode IS NULL;

ALTER TABLE stream_sessions
    ALTER COLUMN catalog_preparation_mode SET DEFAULT 'merchant_preparation_required',
    ALTER COLUMN catalog_preparation_mode SET NOT NULL,
    ADD CONSTRAINT stream_sessions_catalog_preparation_mode_check
        CHECK (catalog_preparation_mode IN ('legacy', 'merchant_preparation_required'));

COMMENT ON COLUMN stream_sessions.catalog_preparation_mode IS
    'Server-owned raw catalog classification; legacy permits raw preparation, merchant_preparation_required requires the P0 merchant-preparation flow.';
