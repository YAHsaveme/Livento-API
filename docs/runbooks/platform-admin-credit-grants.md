# Platform administrator: manual Live Credit grants (M4)

Default off. A platform operator can grant Live Credit to a tenant (for example a tester) through
**durable commands**. Live Credit enforcement is on in production, so a tenant without credit cannot go
live; this is the supported way to give it some without a purchase.

## How it works

1. `POST /api/v1/platform-admin/credit-commands` records the **intent** (tenant, minutes, reason). No
   credit moves. A tenant has at most one unresolved command (`draft`, `dispatching`,
   `pending_reconciliation`); asking again returns it, so the grant key never changes by accident.
2. `POST .../credit-commands/{id}/dispatch` records `dispatch_requested` and moves the command to
   `dispatching` in **one transaction**, then calls usage-service `POST /internal/v1/live-credits/grants`
   with the immutable payload: key `admin:<command id>`, `basis_source=admin_grant`, the **creating** admin
   as the grant actor. No durable record, no call (fail closed).
3. Outcome: `granted` / `replayed` (HTTP 200), `rejected` (a clear 4xx), or `pending_reconciliation`
   (timeout, 5xx, no answer, 408/429): **the credit may already exist**, because usage-service commits before
   it replies.
4. `POST .../credit-commands/{id}/reconcile` (any allowlisted admin) re-sends the identical grant; the ledger
   answers `replayed`, so nothing is credited twice. A command left `dispatching` after a crash is resolved
   the same way. The admin who reconciles is recorded in the event log; the grant actor stays the creator.
5. `GET .../tenants/{tenantId}/credit-summary` shows the balance before and after (audited admin read).

Every step is appended to `platform_admin_credit_command_events` (append-only: no UPDATE, DELETE or
TRUNCATE) with the operator that did it. Writes are limited to 10 per minute per operator and each grant
to `LIVENTO_PLATFORM_ADMIN_MAX_GRANT_MINUTES` (default 600).

## Provisioning (needs the database owner; the service never gets these rights itself)

Migration `000055` creates the tables and the NOLOGIN group role
`platform_admin_commands_<first 16 hex of sha256(database name)>` with exactly: SELECT/INSERT/UPDATE on
`platform_admin_credit_commands`, SELECT/INSERT on `platform_admin_credit_command_events` and USAGE on its
id sequence. Create a login that is only a member of it and put its URL in the environment:

```sql
-- run as a superuser or the database owner; replace the group name with the one the migration created
CREATE ROLE platform_admin_commands_login LOGIN PASSWORD '<generated, not in Git>'
  NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
GRANT platform_admin_commands_<hash> TO platform_admin_commands_login;
```

```dotenv
LIVENTO_PLATFORM_ADMIN_CREDIT_GRANT_ENABLED=true
LIVENTO_PLATFORM_ADMIN_COMMANDS_DATABASE_URL=postgres://platform_admin_commands_login:...@db/livento?sslmode=...
LIVENTO_PLATFORM_ADMIN_MAX_GRANT_MINUTES=600
LIVENTO_PLATFORM_ADMIN_USAGE_URL=http://usage-service:8008
LIVENTO_PLATFORM_ADMIN_USAGE_SECRET=<same value as usage-service LIVE_CREDIT_INTERNAL_SECRET>
```

At startup the service validates the login's effective privileges (not superuser, no ownership, no
DELETE/TRUNCATE, no other table, no SECURITY DEFINER function, member of the group only) and refuses to
start otherwise. The usage secret stays server side.

## Operations

* Commands that need attention: `SELECT id, tenant_id, status, created_by, updated_at FROM
  platform_admin_credit_commands WHERE status IN ('dispatching','pending_reconciliation')`.
* Evidence of who did what: `SELECT * FROM platform_admin_credit_command_events WHERE command_id = '<id>' ORDER BY id`.
* A command stuck in `pending_reconciliation` (reconcile keeps failing, for example a wrong usage secret) is
  never closed automatically as "no credit": a refusal during reconcile proves nothing about the ledger. Fix the
  cause and reconcile again (the grant key makes it safe). **Prefer that over any manual closure.**
* Manual closure as `granted` is always safe once the ledger shows the grant:
  `SELECT amount_ms FROM live_credit_ledger_entries WHERE idempotency_key = 'grant:admin:<command id>'`
  returns a row. Then, in ONE transaction, set the status and write the evidence:

  ```sql
  BEGIN;
  UPDATE platform_admin_credit_commands SET status = 'granted', updated_at = now()
   WHERE id = '<command id>' AND status IN ('pending_reconciliation','dispatching');
  INSERT INTO platform_admin_credit_command_events (command_id, operator, event, detail)
   VALUES ('<command id>', '<your name>', 'granted', 'manual_closure');
  COMMIT;
  ```
* **Manual closure as `rejected` is dangerous and is NOT a routine step.** "No ledger row" at one instant does not prove
  none will appear: a reconcile that already started can still commit the original grant, and a `rejected` command frees
  the tenant, so a new command (new key) could then credit the same tenant a second time. Do it only after the writer is
  QUIESCED: set `LIVENTO_PLATFORM_ADMIN_CREDIT_GRANT_ENABLED=false`, restart platform-admin-service, wait at least one
  minute (the usage call times out after 8 s and the outcome write after 5 s), re-check that the ledger query above
  returns NO row, and only then run the same two statements with `'rejected'`. Re-enable the flag afterwards. Never
  edit a command that is `granted` or `replayed`: the trigger refuses it.
* Commands are never deleted. The trigger refuses any other transition.
* Rollback: the schema is additive. Do not run migration `000055` down once commands exist (it discards the
  evidence); switch the feature off instead.
