-- M4 hardening: a credit command can no longer be closed as `rejected` once a reconcile was ever requested,
-- and a pending_reconciliation command can never become `rejected`.
--
-- Why: `rejected` frees the tenant (it leaves the partial unique index) and a new command gets a NEW grant key.
-- After a reconcile started, the original grant may still commit (the usage call is made after the reconcile is
-- recorded, from any replica), so "no ledger row now" proves nothing and a late `rejected` could lead to a
-- second credit. The application refuses it; this makes the database refuse it too, for every writer and for a
-- manual closure by the database owner.
--
-- The fence is a MONOTONIC COLUMN on the command row (reconcile_requested_at), set by BeginReconcile in the
-- same locked transaction that records the event. A direct `UPDATE ... SET status='rejected'` that was blocked on
-- the row lock is re-evaluated by PostgreSQL against the newest committed row version, so the guard below sees
-- the fence in OLD even when the reconcile committed while the close was waiting (reading the events table
-- instead would use the closing statement's older snapshot).
ALTER TABLE platform_admin_credit_commands ADD COLUMN reconcile_requested_at timestamptz;
UPDATE platform_admin_credit_commands c
   SET reconcile_requested_at = e.first_at
  FROM (SELECT command_id, min(at) AS first_at FROM platform_admin_credit_command_events
         WHERE event = 'reconcile_requested' GROUP BY command_id) e
 WHERE e.command_id = c.id;

-- `failed` was never set by any code path and no transition reaches it: remove it so it cannot be used to
-- free a tenant either (insert-only before).
DO $$ BEGIN
 IF EXISTS (SELECT 1 FROM platform_admin_credit_commands WHERE status = 'failed') THEN
  RAISE EXCEPTION 'platform_admin_credit_commands has rows in status failed (no code path sets it): resolve them by hand before migrating';
 END IF;
END $$;
ALTER TABLE platform_admin_credit_commands DROP CONSTRAINT platform_admin_credit_commands_status_check;
ALTER TABLE platform_admin_credit_commands ADD CONSTRAINT platform_admin_credit_commands_status_check
 CHECK (status IN ('draft','dispatching','granted','replayed','rejected','pending_reconciliation'));

CREATE OR REPLACE FUNCTION platform_admin_credit_commands_guard() RETURNS trigger
 LANGUAGE plpgsql AS $$
BEGIN
 IF NEW.id <> OLD.id OR NEW.tenant_id <> OLD.tenant_id OR NEW.amount_ms <> OLD.amount_ms OR NEW.reason <> OLD.reason
    OR NEW.grant_key <> OLD.grant_key OR NEW.created_by <> OLD.created_by OR NEW.created_at <> OLD.created_at THEN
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

-- Version-independent fence: whoever records a 'reconcile_requested' event (an old replica during a rolling
-- deploy, a manual insert) sets the fence in the same transaction. The UPDATE takes the same row lock, so a
-- blocked closing UPDATE is re-evaluated against it. BeginReconcile also sets it explicitly (same value rule).
CREATE OR REPLACE FUNCTION platform_admin_credit_command_event_fence() RETURNS trigger
 LANGUAGE plpgsql AS $$
BEGIN
 UPDATE platform_admin_credit_commands SET reconcile_requested_at = COALESCE(reconcile_requested_at, now())
  WHERE id = NEW.command_id;
 RETURN NULL;
END; $$;
CREATE TRIGGER platform_admin_credit_command_events_fence AFTER INSERT ON platform_admin_credit_command_events
 FOR EACH ROW WHEN (NEW.event = 'reconcile_requested') EXECUTE FUNCTION platform_admin_credit_command_event_fence();
