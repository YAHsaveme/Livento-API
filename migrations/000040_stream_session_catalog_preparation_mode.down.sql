ALTER TABLE stream_sessions
    DROP CONSTRAINT stream_sessions_catalog_preparation_mode_check,
    DROP COLUMN catalog_preparation_mode;
