SET LOCAL lock_timeout = '5s';
-- Never destroys evidence (golang-migrate marks the version dirty before down SQL): when a credit-wallet command, a trial flag
-- or an operator deduction exists, everything is kept (rerun 000103 up to be consistent). Old binaries ignore the new columns.
DO $mig$
BEGIN
    IF EXISTS (SELECT 1 FROM platform_admin_credit_commands WHERE wallet <> 'minutes' OR action <> 'grant' OR trial OR ref IS NOT NULL)
       OR EXISTS (SELECT 1 FROM live_credit_ledger_entries WHERE entry_kind = 'adjustment' AND business_session_id IS NULL) THEN
        RAISE NOTICE 'wallet command rollback preserved the new columns and the ledger shape';
        RETURN;
    END IF;
    ALTER TABLE live_credit_ledger_entries DROP CONSTRAINT live_credit_ledger_shape_check;
    ALTER TABLE live_credit_ledger_entries ADD CONSTRAINT live_credit_ledger_shape_check CHECK (
        (entry_kind = 'grant' AND direction = 'credit' AND amount_ms > 0
            AND business_session_id IS NULL AND runtime_session_id IS NULL AND generation IS NULL
            AND actor_id <> '' AND reason_code <> '')
        OR (entry_kind = 'usage' AND direction = 'debit' AND amount_ms > 0
            AND business_session_id IS NOT NULL AND runtime_session_id IS NOT NULL AND generation IS NOT NULL)
        OR (entry_kind = 'adjustment' AND reason_code <> ''
            AND business_session_id IS NOT NULL AND runtime_session_id IS NOT NULL AND generation IS NOT NULL));
    DROP INDEX IF EXISTS idx_platform_admin_credit_commands_trial;
    ALTER TABLE platform_admin_credit_commands
        DROP CONSTRAINT platform_admin_credit_commands_wallet_check,
        DROP CONSTRAINT platform_admin_credit_commands_action_check,
        DROP CONSTRAINT platform_admin_credit_commands_amount_shape_check,
        DROP CONSTRAINT platform_admin_credit_commands_trial_check,
        DROP CONSTRAINT platform_admin_credit_commands_consume_key_check,
        DROP CONSTRAINT platform_admin_credit_commands_ref_check,
        DROP CONSTRAINT platform_admin_credit_commands_dup_trial_check;
    CREATE OR REPLACE FUNCTION platform_admin_credit_commands_guard() RETURNS trigger
     LANGUAGE plpgsql AS $g$
    BEGIN
     IF NEW.id <> OLD.id OR NEW.tenant_id <> OLD.tenant_id OR NEW.amount_ms <> OLD.amount_ms OR NEW.reason <> OLD.reason
        OR NEW.grant_key <> OLD.grant_key OR NEW.created_by <> OLD.created_by OR NEW.created_at <> OLD.created_at THEN
      RAISE EXCEPTION 'the payload of a credit command is immutable';
     END IF;
     IF OLD.reconcile_requested_at IS NOT NULL AND NEW.reconcile_requested_at IS DISTINCT FROM OLD.reconcile_requested_at THEN
      RAISE EXCEPTION 'the reconcile fence of a credit command cannot change once set';
     END IF;
     IF NEW.status <> OLD.status AND NOT (
        (OLD.status = 'draft' AND NEW.status = 'dispatching')
        OR (OLD.status = 'dispatching' AND NEW.status IN ('granted','replayed','pending_reconciliation'))
        OR (OLD.status = 'dispatching' AND NEW.status = 'rejected' AND OLD.reconcile_requested_at IS NULL)
        OR (OLD.status = 'pending_reconciliation' AND NEW.status IN ('granted','replayed'))) THEN
      RAISE EXCEPTION 'credit command transition % -> % is not allowed', OLD.status, NEW.status;
     END IF;
     RETURN NEW;
    END; $g$;
    ALTER TABLE platform_admin_credit_commands
        ADD CONSTRAINT platform_admin_credit_commands_amount_ms_check CHECK (amount_ms > 0),
        DROP COLUMN wallet, DROP COLUMN action, DROP COLUMN trial, DROP COLUMN duplicate_trial_confirmed,
        DROP COLUMN amount_credit, DROP COLUMN consume_key, DROP COLUMN ref;
END $mig$;
