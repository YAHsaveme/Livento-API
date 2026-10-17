-- Restores the 000055 guard (which allowed `rejected` from pending_reconciliation and after a reconcile).
-- Development rollback only: that is the weaker rule. In production keep 000056 and roll the application back.
ALTER TABLE platform_admin_credit_commands DROP CONSTRAINT platform_admin_credit_commands_status_check;
ALTER TABLE platform_admin_credit_commands ADD CONSTRAINT platform_admin_credit_commands_status_check
 CHECK (status IN ('draft','dispatching','granted','replayed','rejected','failed','pending_reconciliation'));
CREATE OR REPLACE FUNCTION platform_admin_credit_commands_guard() RETURNS trigger
 LANGUAGE plpgsql AS $$
BEGIN
 IF NEW.id <> OLD.id OR NEW.tenant_id <> OLD.tenant_id OR NEW.amount_ms <> OLD.amount_ms OR NEW.reason <> OLD.reason
    OR NEW.grant_key <> OLD.grant_key OR NEW.created_by <> OLD.created_by OR NEW.created_at <> OLD.created_at THEN
  RAISE EXCEPTION 'the payload of a credit command is immutable';
 END IF;
 IF NEW.status <> OLD.status AND NOT (
    (OLD.status = 'draft' AND NEW.status = 'dispatching')
    OR (OLD.status = 'dispatching' AND NEW.status IN ('granted','replayed','rejected','pending_reconciliation'))
    OR (OLD.status = 'pending_reconciliation' AND NEW.status IN ('granted','replayed','rejected'))) THEN
  RAISE EXCEPTION 'credit command transition % -> % is not allowed', OLD.status, NEW.status;
 END IF;
 RETURN NEW;
END; $$;
DROP TRIGGER IF EXISTS platform_admin_credit_command_events_fence ON platform_admin_credit_command_events;
DROP FUNCTION IF EXISTS platform_admin_credit_command_event_fence();
-- the trigger function above no longer refers to the column; drop it last
ALTER TABLE platform_admin_credit_commands DROP COLUMN IF EXISTS reconcile_requested_at;
