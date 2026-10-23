-- Retain withdrawal evidence during a code rollback; replay is safe.
DO $$ BEGIN RAISE NOTICE 'Studio consent retained'; END $$;
