-- M4: manual Live Credit grants by a platform administrator, as DURABLE COMMANDS.
-- A command carries an immutable payload (tenant, amount, reason, grant key, the creating admin as
-- the grant actor); its state is mutable, and every step is appended to an append-only event log
-- that also records WHICH admin did it. Additive: nothing existing is changed except the audit
-- route allow-list.

CREATE TABLE platform_admin_credit_commands (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 tenant_id uuid NOT NULL REFERENCES tenants(id) ON DELETE RESTRICT,
 amount_ms bigint NOT NULL CHECK (amount_ms > 0),
 reason text NOT NULL CHECK (char_length(reason) BETWEEN 3 AND 64), -- ledger reason_code is VARCHAR(64)
 grant_key text NOT NULL,
 created_by text NOT NULL CHECK (char_length(created_by) BETWEEN 1 AND 100),
 status text NOT NULL DEFAULT 'draft'
  CHECK (status IN ('draft','dispatching','granted','replayed','rejected','failed','pending_reconciliation')),
 last_http_status integer,
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_at timestamptz NOT NULL DEFAULT now(),
 CONSTRAINT platform_admin_credit_commands_key_check CHECK (grant_key = 'admin:' || id::text),
 CONSTRAINT platform_admin_credit_commands_key_unique UNIQUE (grant_key)
);
-- One unresolved command per tenant: reopening the form, a concurrent create or a retry after a crash
-- returns the same command (and therefore the same grant key), never a second one.
CREATE UNIQUE INDEX uq_platform_admin_credit_commands_open
 ON platform_admin_credit_commands (tenant_id)
 WHERE status IN ('draft','dispatching','pending_reconciliation');
CREATE INDEX idx_platform_admin_credit_commands_tenant ON platform_admin_credit_commands (tenant_id, created_at DESC);

-- The payload is immutable at the database level and a resolved command never changes state again
-- (the application role has table-wide UPDATE, so the guard lives here). Note: the transition list is a
-- floor, not the whole rule: the application additionally refuses `rejected` for a command that was ever
-- reconciled (a first attempt may have committed); the database does not know about reconcile events.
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
REVOKE ALL ON FUNCTION platform_admin_credit_commands_guard() FROM PUBLIC;
CREATE TRIGGER platform_admin_credit_commands_guard BEFORE UPDATE ON platform_admin_credit_commands
 FOR EACH ROW EXECUTE FUNCTION platform_admin_credit_commands_guard();

CREATE TABLE platform_admin_credit_command_events (
 id bigserial PRIMARY KEY,
 command_id uuid NOT NULL REFERENCES platform_admin_credit_commands(id) ON DELETE RESTRICT,
 at timestamptz NOT NULL DEFAULT now(),
 operator text NOT NULL CHECK (char_length(operator) BETWEEN 1 AND 100),
 event text NOT NULL CHECK (event IN ('created','dispatch_requested','granted','replayed','rejected','failed','ambiguous','reconcile_requested')),
 http_status integer,
 detail text CHECK (detail IS NULL OR char_length(detail) <= 200)
);
CREATE INDEX idx_platform_admin_credit_command_events_command ON platform_admin_credit_command_events (command_id, id);

CREATE OR REPLACE FUNCTION platform_admin_credit_events_append_only() RETURNS trigger
 LANGUAGE plpgsql AS $$
BEGIN RAISE EXCEPTION 'platform admin credit command events are append-only'; END; $$;
REVOKE ALL ON FUNCTION platform_admin_credit_events_append_only() FROM PUBLIC;
CREATE TRIGGER platform_admin_credit_events_no_edit BEFORE UPDATE OR DELETE ON platform_admin_credit_command_events
 FOR EACH ROW EXECUTE FUNCTION platform_admin_credit_events_append_only();
CREATE TRIGGER platform_admin_credit_events_no_truncate BEFORE TRUNCATE ON platform_admin_credit_command_events
 FOR EACH STATEMENT EXECUTE FUNCTION platform_admin_credit_events_append_only();

REVOKE ALL ON platform_admin_credit_commands, platform_admin_credit_command_events FROM PUBLIC;
REVOKE ALL ON SEQUENCE platform_admin_credit_command_events_id_seq FROM PUBLIC;

-- Access log of the new routes.
ALTER TABLE platform_admin_audit DROP CONSTRAINT platform_admin_audit_route_check;
ALTER TABLE platform_admin_audit ADD CONSTRAINT platform_admin_audit_route_check
 CHECK (route IN ('dashboard','unknown','authoring-settings','credit-commands','credit-summary'));

-- A dedicated group role (same convention as the authoring settings role): an operator creates a LOGIN
-- role that is a member of it and puts its URL in LIVENTO_PLATFORM_ADMIN_COMMANDS_DATABASE_URL.
DO $$
DECLARE commands_role text := 'platform_admin_commands_' || left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16);
BEGIN
 IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname=commands_role) THEN
  EXECUTE format('CREATE ROLE %I NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS', commands_role);
 END IF;
 EXECUTE format('GRANT USAGE ON SCHEMA public TO %I', commands_role);
 EXECUTE format('GRANT SELECT,INSERT,UPDATE ON platform_admin_credit_commands TO %I', commands_role);
 EXECUTE format('GRANT SELECT,INSERT ON platform_admin_credit_command_events TO %I', commands_role);
 EXECUTE format('GRANT USAGE ON SEQUENCE platform_admin_credit_command_events_id_seq TO %I', commands_role);
END $$;
