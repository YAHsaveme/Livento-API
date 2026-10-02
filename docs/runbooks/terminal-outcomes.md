# Durable terminal outcomes (P0-FB-019, disabled slice)

Contract: C-TERMINAL-001. Migration `000047_ai_runtime_terminal_outcomes` (provisional number, renumbered at merge).
Service: `ai-connector-service`. This slice stores and reads terminal outcomes only. It does not change
`stream_sessions`, the legacy `EmergencyStop -> failed` mapping, credits, or any Web behavior.

## Status: DISABLED

The receiver is mounted at `/internal/v1/execution-terminal` and rejects **every** call with `503
TERMINAL_OUTCOMES_DISABLED` (before authentication and before any database access) unless both are set:

| Variable | Default | Meaning |
|---|---|---|
| `AI_EXECUTION_TERMINAL_ENABLED` | `false` | Master switch. |
| `AI_EXECUTION_TERMINAL_SECRET` | empty | Dedicated shared secret, sent as `X-Livento-Internal-Secret`. Enabled with an empty secret is still disabled. |

Do not enable in any environment until the gated step-3 slice (business mapping, stop-charge hook, Web display)
is merged and Main Management records the activation. The Runtime side is gated separately by its own
`execution.terminal.v1` capability; while it is absent nothing calls this endpoint.

## Endpoints (internal, secret-authenticated)

- `POST /records` - the Runtime (or the API supervisor, P0-FB-020) delivers a terminal record.
  `201 created`, `200 replayed` (idempotent on `terminal_record_id` + `record_hash`; a replay may advance cleanup
  monotonically), `409 already_terminal` (first durable terminal wins; the attempt is audited as
  `late_success`, `late_failure` or `conflicting_terminal`), `409 stale_generation`, `409 binding_mismatch`, `404 UNKNOWN_SESSION`,
  `422 INVALID_TERMINAL_RECORD`, `413`, `503` (retry).
- `GET /tenants/{tenantID}/sessions/{sessionID}[/generations/{generation}]` - reader (latest, or one generation).

A failure found after `ENDED` was recorded never rewrites the phase: it sets `cleanup.status=failed` and appends a
`late_failure` event. `FAILED` is never rewritten to `ENDED`.

## Tenant isolation: what RLS does and does not guarantee

* Both tables have row level security **enabled and forced** on `app.current_tenant`. Forced RLS applies to the
  table owner too, so every statement must run in a transaction that first calls
  `set_config('app.current_tenant', <tenant uuid>, true)`; a session with no tenant bound sees no rows.
* `app.current_tenant` is an ordinary, settable setting. **RLS is therefore a guard against a missing or wrong
  `WHERE`, not an authorization boundary against a role that can run arbitrary SQL**: any role holding the grants
  below can set the setting to another tenant's id and read that tenant's terminal rows. Use a role that is not a
  superuser and not `BYPASSRLS`, give it only these grants, and never hand it to anything but the service. A
  superuser or `BYPASSRLS` role ignores RLS entirely.
* The only **writer** (the callback) does not depend on the body's tenant. It calls
  `ai_runtime_terminal_bind(runtime_session_id, generation)`, a narrow `SECURITY DEFINER` lookup with a pinned
  `search_path` that returns only `(tenant, business session, generation_match)` of that one runtime session id
  from `ai_runtime_sessions`, takes the tenant for `app.current_tenant` from that result, and rejects the record
  (`409 binding_mismatch`, nothing written) when its claimed tenant or business session differs. The lookup
  `FOR SHARE`-locks the mapping row for the rest of the transaction, so a concurrent restart cannot commit a new
  generation between the check and the insert; a stale-generation record gets `409 stale_generation`.
  A redelivery of an already stored record is accepted after the mapping moved on (its id is a hash over tenant,
  session, runtime session and generation, so it verifies itself).
* The internal **reader** takes the tenant from the URL and is authenticated by the shared secret only; it is an
  operator/internal surface, not a tenant-facing one. The tenant-facing display (Web) must go through the API
  record, never this endpoint.

## Database role requirements

* The migration needs only ordinary DDL rights (a `CREATEROLE` non-superuser that owns the database is enough).
  It creates no roles and issues no grants, and revokes `EXECUTE` on the lookup from `PUBLIC`.
* The `SECURITY DEFINER` function runs as its owner and must be owned by a role that can read
  `ai_runtime_sessions` (the migrator/owner; that table's RLS is not forced).

Minimum application grants (run once as the owner after the migration):

```sql
GRANT USAGE ON SCHEMA public TO livento_app;
GRANT SELECT, INSERT ON ai_runtime_terminal_outcomes, ai_runtime_terminal_events TO livento_app;
GRANT UPDATE (cleanup_status, cleanup_attempts, cleanup_last_error_class, cleanup_refs, evidence_refs, reconciled_at)
    ON ai_runtime_terminal_outcomes TO livento_app;
GRANT EXECUTE ON FUNCTION ai_runtime_terminal_bind(TEXT, TEXT) TO livento_app;
```

The application needs no privilege on `ai_runtime_sessions` (the lookup is the definer's). There is deliberately
no `DELETE` grant or policy. Column-level `UPDATE` plus the `ai_runtime_terminal_outcomes_guard` trigger keep the
terminal core immutable (even for the owner and superusers) and make cleanup strictly monotonic: status only
advances `pending -> retrying -> succeeded|failed` and `succeeded -> failed`, `failed` is final, attempts never
decrease, the error class is set once, and cleanup/evidence reference maps are fill-only.
`ai_runtime_terminal_events` is append-only.

## Tenant offboarding

Neither table cascades from `tenants`, and `stream_sessions` does not cascade into them: deleting a tenant or a
session that has terminal history fails with a foreign-key error. Offboarding must first archive
`ai_runtime_terminal_outcomes` and `ai_runtime_terminal_events` for the tenant (export, then remove as the
owner/superuser in an audited maintenance step), and only then delete the tenant.

## Operations

* Identity limits: every identity part and command field is at most 255 bytes; tenant and business session must be
  UUIDs; the body is capped at 64 KiB; evidence refs at 512 bytes.
* `reconciled_at` stays `NULL` in this slice: the business state is not applied until step 3.
* Rollback: `migrate down 1` drops both tables and the two trigger functions. No other object depends on them.
* Redelivery of a record whose generation was superseded is still accepted as an idempotent replay if it is
  already stored; a new record for a superseded generation is rejected `stale_generation`.
