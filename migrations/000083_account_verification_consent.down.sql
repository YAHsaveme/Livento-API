-- Verification and consent evidence is retained during code rollback.
-- Removing it needs an explicit, reviewed data-retention decision.
DO $$ BEGIN RAISE NOTICE 'Account verification/consent evidence retained'; END $$;
