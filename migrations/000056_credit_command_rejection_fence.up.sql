-- M4 hardening: a credit command can no longer be closed as `rejected` once a reconcile was ever requested,
-- and a pending_reconciliation command can never become `rejected`.
--
-- Why: `rejected` frees the tenant (it leaves the partial unique index) and a new command gets a NEW grant key.
-- After a reconcile started, the original grant may still commit (the usage call is made after the event is
-- recorded, from any replica), so "no ledger row now" proves nothing and a manual or late `rejected` could
-- lead to a second credit. The application already refuses it; this makes the database refuse it too, for every
-- writer and for manual closure by the database owner. `granted` / `replayed` stay available for a command whose
-- grant is proven by the ledger.
CREATE OR REPLACE FUNCTION platform_admin_credit_commands_guard() RETURNS trigger
 LANGUAGE plpgsql AS $$
BEGIN
 IF NEW.id <> OLD.id OR NEW.tenant_id <> OLD.tenant_id OR NEW.amount_ms <> OLD.amount_ms OR NEW.reason <> OLD.reason
    OR NEW.grant_key <> OLD.grant_key OR NEW.created_by <> OLD.created_by OR NEW.created_at <> OLD.created_at THEN
  RAISE EXCEPTION 'the payload of a credit command is immutable';
 END IF;
 IF NEW.status <> OLD.status AND NOT (
    (OLD.status = 'draft' AND NEW.status = 'dispatching')
    OR (OLD.status = 'dispatching' AND NEW.status IN ('granted','replayed','pending_reconciliation'))
    OR (OLD.status = 'dispatching' AND NEW.status = 'rejected' AND NOT EXISTS (
         SELECT 1 FROM platform_admin_credit_command_events e
          WHERE e.command_id = OLD.id AND e.event = 'reconcile_requested'))
    OR (OLD.status = 'pending_reconciliation' AND NEW.status IN ('granted','replayed'))) THEN
  RAISE EXCEPTION 'credit command transition % -> % is not allowed', OLD.status, NEW.status;
 END IF;
 RETURN NEW;
END; $$;
