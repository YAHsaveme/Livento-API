-- Keep recipient intent/read evidence and its atomic producer during code rollback.
DO $$ BEGIN RAISE NOTICE 'notification inbox evidence preserved; code rollback does not erase operational history'; END $$;
