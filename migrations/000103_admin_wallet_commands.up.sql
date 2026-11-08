-- Group 3A: one durable command table for every manual wallet operation of a platform administrator.
-- A command is still one operation on ONE wallet: grant or deduct live minutes, grant / deduct / refund credit, with the
-- trial flag (a 10 minute, 7 day grant). All existing rows are plain minute grants and keep working unchanged.
-- Also lets the live minute ledger record an operator DEDUCTION (an `adjustment` debit that belongs to no session).
SET LOCAL lock_timeout = '5s';

-- The first run adds the columns and tags the trials granted before them (every status, DRAFTS included: a pre-upgrade draft is
-- dispatched later and must count as a trial). It runs while the 000056 guard is still in place, which does not know the new
-- columns. A rerun finds the columns and never touches a row again (the new guard makes the payload immutable).
DO $first$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = 'public' AND table_name = 'platform_admin_credit_commands' AND column_name = 'trial') THEN
        ALTER TABLE platform_admin_credit_commands
            ADD COLUMN IF NOT EXISTS wallet TEXT NOT NULL DEFAULT 'minutes',
            ADD COLUMN IF NOT EXISTS action TEXT NOT NULL DEFAULT 'grant',
            ADD COLUMN IF NOT EXISTS trial BOOLEAN NOT NULL DEFAULT FALSE,
            ADD COLUMN IF NOT EXISTS duplicate_trial_confirmed BOOLEAN NOT NULL DEFAULT FALSE,
            ADD COLUMN IF NOT EXISTS amount_credit BIGINT,
            ADD COLUMN IF NOT EXISTS consume_key TEXT,
            ADD COLUMN IF NOT EXISTS ref TEXT;
        -- trials are recognisable by their exact shape: 10 minutes with a 14 day validity
        UPDATE platform_admin_credit_commands SET trial = TRUE WHERE amount_ms = 600000 AND validity_seconds = 1209600;
    END IF;
END $first$;

ALTER TABLE platform_admin_credit_commands
    ADD COLUMN IF NOT EXISTS wallet TEXT NOT NULL DEFAULT 'minutes',
    ADD COLUMN IF NOT EXISTS action TEXT NOT NULL DEFAULT 'grant',
    ADD COLUMN IF NOT EXISTS trial BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN IF NOT EXISTS duplicate_trial_confirmed BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN IF NOT EXISTS amount_credit BIGINT,
    ADD COLUMN IF NOT EXISTS consume_key TEXT,
    ADD COLUMN IF NOT EXISTS ref TEXT;

ALTER TABLE platform_admin_credit_commands DROP CONSTRAINT IF EXISTS platform_admin_credit_commands_amount_ms_check;
-- Repeatable: a direct rerun, or an up after a down that kept its data, replaces every constraint it owns.
ALTER TABLE platform_admin_credit_commands
    DROP CONSTRAINT IF EXISTS platform_admin_credit_commands_wallet_check,
    DROP CONSTRAINT IF EXISTS platform_admin_credit_commands_action_check,
    DROP CONSTRAINT IF EXISTS platform_admin_credit_commands_amount_shape_check,
    DROP CONSTRAINT IF EXISTS platform_admin_credit_commands_trial_check,
    DROP CONSTRAINT IF EXISTS platform_admin_credit_commands_consume_key_check,
    DROP CONSTRAINT IF EXISTS platform_admin_credit_commands_ref_check,
    DROP CONSTRAINT IF EXISTS platform_admin_credit_commands_dup_trial_check;
ALTER TABLE platform_admin_credit_commands
    ADD CONSTRAINT platform_admin_credit_commands_wallet_check CHECK (wallet IN ('minutes', 'credit')),
    ADD CONSTRAINT platform_admin_credit_commands_action_check CHECK (action IN ('grant', 'deduct', 'refund')),
    ADD CONSTRAINT platform_admin_credit_commands_amount_shape_check CHECK (
        (wallet = 'minutes' AND action IN ('grant', 'deduct') AND amount_ms > 0 AND amount_credit IS NULL)
        OR (wallet = 'credit' AND amount_ms = 0 AND amount_credit > 0 AND amount_credit <= 1000000000)),
    ADD CONSTRAINT platform_admin_credit_commands_trial_check CHECK (NOT trial OR (wallet = 'minutes' AND action = 'grant')),
    ADD CONSTRAINT platform_admin_credit_commands_consume_key_check CHECK (
        consume_key IS NULL OR (action = 'refund' AND char_length(consume_key) BETWEEN 1 AND 200)),
    ADD CONSTRAINT platform_admin_credit_commands_ref_check CHECK (ref IS NULL OR char_length(ref) BETWEEN 1 AND 64),
    ADD CONSTRAINT platform_admin_credit_commands_dup_trial_check CHECK (NOT duplicate_trial_confirmed OR trial);
CREATE INDEX IF NOT EXISTS idx_platform_admin_credit_commands_trial ON platform_admin_credit_commands (tenant_id) WHERE trial;

-- Same guard as 000056 plus the new payload columns (immutable once the command exists).
CREATE OR REPLACE FUNCTION platform_admin_credit_commands_guard() RETURNS trigger
 LANGUAGE plpgsql AS $$
BEGIN
 IF NEW.id <> OLD.id OR NEW.tenant_id <> OLD.tenant_id OR NEW.amount_ms <> OLD.amount_ms OR NEW.reason <> OLD.reason
    OR NEW.grant_key <> OLD.grant_key OR NEW.created_by <> OLD.created_by OR NEW.created_at <> OLD.created_at
    OR NEW.wallet <> OLD.wallet OR NEW.action <> OLD.action OR NEW.trial <> OLD.trial
    OR NEW.duplicate_trial_confirmed <> OLD.duplicate_trial_confirmed
    OR NEW.amount_credit IS DISTINCT FROM OLD.amount_credit OR NEW.consume_key IS DISTINCT FROM OLD.consume_key
    OR NEW.ref IS DISTINCT FROM OLD.ref THEN
  RAISE EXCEPTION 'the payload of a credit command is immutable';
 END IF;
 -- the fence only ever moves from NULL to a time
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
END; $$;

-- Live minute ledger: an operator deduction is an `adjustment` debit of a positive amount that belongs to no session
-- (a grant has no session either). Every other shape is unchanged.
ALTER TABLE live_credit_ledger_entries DROP CONSTRAINT IF EXISTS live_credit_ledger_shape_check;
ALTER TABLE live_credit_ledger_entries ADD CONSTRAINT live_credit_ledger_shape_check CHECK (
    (entry_kind = 'grant' AND direction = 'credit' AND amount_ms > 0
        AND business_session_id IS NULL AND runtime_session_id IS NULL AND generation IS NULL
        AND actor_id <> '' AND reason_code <> '')
    OR (entry_kind = 'usage' AND direction = 'debit' AND amount_ms > 0
        AND business_session_id IS NOT NULL AND runtime_session_id IS NOT NULL AND generation IS NOT NULL)
    OR (entry_kind = 'adjustment' AND reason_code <> ''
        AND business_session_id IS NOT NULL AND runtime_session_id IS NOT NULL AND generation IS NOT NULL)
    OR (entry_kind = 'adjustment' AND direction = 'debit' AND amount_ms > 0
        AND business_session_id IS NULL AND runtime_session_id IS NULL AND generation IS NULL
        AND actor_id <> '' AND reason_code <> '')
);
