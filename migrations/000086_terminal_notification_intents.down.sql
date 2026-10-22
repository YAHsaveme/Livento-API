-- Preserve pending intents and receipts through application rollback.
DO $$ BEGIN RAISE NOTICE 'terminal notification intents and trigger retained; no historical replay'; END $$;
