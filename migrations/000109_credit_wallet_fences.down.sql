SET LOCAL lock_timeout = '5s';
-- golang-migrate marks the version dirty before running down SQL, so this never refuses: a fence is protective state (it keeps
-- a closed attempt from charging late), so the table is kept when it holds any. An unused install drops cleanly.
DO $mig$
DECLARE has_rows boolean;
BEGIN
    IF to_regclass('credit_wallet_fences') IS NOT NULL THEN
        EXECUTE 'SELECT EXISTS (SELECT 1 FROM credit_wallet_fences)' INTO has_rows;
        IF has_rows THEN
            RAISE NOTICE 'credit wallet fences kept because fences exist';
        ELSE
            DROP TABLE credit_wallet_fences;
        END IF;
    END IF;
END $mig$;
