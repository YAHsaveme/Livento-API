# Platform administrator: manual wallet grants (M4; live minutes, photo units, video units)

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
  cause and reconcile again (the grant key makes it safe, from any admin and any replica). **This is the only way
  to resolve it unless the ledger already shows the grant.**
* Manual closure as `granted` is allowed ONLY when the ledger proves the grant for THIS command. The ledger key is
  unique per tenant, not globally, so the proof is scoped to the command's tenant and compares the whole payload. Proof,
  closure and evidence are ONE statement, so nothing is closed without the proof and no event is written for a command
  that was not closed (replace the two placeholders):

  ```sql
  WITH proof AS (
    SELECT c.id
      FROM platform_admin_credit_commands c
      JOIN live_credit_ledger_entries l
        ON l.tenant_id = c.tenant_id AND l.idempotency_key = 'grant:' || c.grant_key
     WHERE c.id = '<command id>'
       AND l.entry_kind = 'grant' AND l.direction = 'credit'
       AND l.amount_ms = c.amount_ms AND l.actor_id = c.created_by AND l.reason_code = c.reason
       AND l.basis->>'source' = 'admin_grant' AND l.basis->>'ref' = c.id::text
  ), closed AS (
    UPDATE platform_admin_credit_commands SET status = 'granted', updated_at = now()
     WHERE id IN (SELECT id FROM proof) AND status IN ('pending_reconciliation','dispatching')
    RETURNING id
  )
  INSERT INTO platform_admin_credit_command_events (command_id, operator, event, detail)
  SELECT id, '<your name>', 'granted', 'manual_closure' FROM closed;
  ```
  `INSERT 0 1` means it was proven and closed; `INSERT 0 0` means NOT proven (no row, or a row that differs): leave the
  command pending and investigate.
* **There is no manual `rejected`.** Migration `000056` makes the database refuse it: `rejected` is only possible for a
  command that was never reconciled (a clear refusal of the first dispatch), and a `pending_reconciliation` command can
  only become `granted` or `replayed`. A reconcile can still be running on any replica, so "no ledger row" at one instant
  never proves that no credit will appear, and a rejected command would free the tenant for a second grant under a new key.
  A command that can never be resolved is an incident for engineering (a new, time-fenced abandon procedure would need
  its own migration), not a manual step.
* Commands are never deleted. The trigger refuses any other transition.
* Rollback: the schema is additive. Do not run migration `000055` down once commands exist (it discards the
  evidence); switch the feature off instead.

## Photo and video units (3A, reshaped 2026-11-08)

The same commands also grant, deduct and refund photo units (lượt tạo ảnh) and video units (lượt tạo video). Body: `wallet` is
`minutes` (default), `photo` or `video`; units go in `units` (1..`LIVENTO_PLATFORM_ADMIN_MAX_GRANT_UNITS`, default 5000), minutes in
`minutes`. The two unit wallets are separate and never convert; a refund with `consume_key` returns the units to the lots of the same
kind. `GET /api/v1/platform-admin/tenants/{tenantId}/wallets` shows the three balances (`minutes`, `photo_units`, `video_units`) with
their lots, sources and recent movements. `GET /api/v1/platform-admin/revenue/plans` reports `photo_units_sold` / `video_units_sold`
per plan and `units_used` (net of refunds) per kind. Reading these needs migration 000111 (two read-only views).
The switch and the route names keep their historical `credit` spelling (`LIVENTO_PLATFORM_ADMIN_CREDIT_GRANT_ENABLED`,
`/credit-commands`, `CREDIT_*` error codes): they belong to the deployed live-minute grant and were not renamed.
