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
  `late_success`, `late_failure` or `conflicting_terminal`), `409 stale_generation`, `404 UNKNOWN_SESSION`,
  `422 INVALID_TERMINAL_RECORD`, `413`, `503` (retry).
- `GET /tenants/{tenantID}/sessions/{sessionID}[/generations/{generation}]` - reader (latest, or one generation).

A failure found after `ENDED` was recorded never rewrites the phase: it sets `cleanup.status=failed` and appends a
`late_failure` event. `FAILED` is never rewritten to `ENDED`.

## Database role requirements

* Both tables have row level security **enabled and forced**, with policies keyed on `app.current_tenant`.
  Forced RLS applies to the table owner too, so every statement must run in a transaction that first calls
  `set_config('app.current_tenant', <tenant uuid>, true)`. The repository does this. A session with no tenant set
  sees no rows.
* Use a role that is **not** a superuser and **not** `BYPASSRLS` for the service. A superuser or `BYPASSRLS` role
  ignores RLS, so tenant isolation then rests on application code alone.
* There is no cross-tenant read path and no `SECURITY DEFINER` function in this slice. The supervisor scan of
  P0-FB-020 must add its own narrowly scoped, `search_path`-pinned function; never a self-settable setting.
* The migration needs only ordinary DDL rights on the schema (a `CREATEROLE` non-superuser migrator that owns the
  database is sufficient). It creates no roles and issues no grants.

Minimum application grants (run once as the table owner after the migration):

```sql
GRANT USAGE ON SCHEMA public TO livento_app;
GRANT SELECT ON ai_runtime_sessions TO livento_app;   -- current generation check (no FOR SHARE, so no UPDATE needed)
GRANT SELECT, INSERT ON ai_runtime_terminal_outcomes, ai_runtime_terminal_events TO livento_app;
GRANT UPDATE (cleanup_status, cleanup_attempts, cleanup_last_error_class, cleanup_refs, evidence_refs, reconciled_at)
    ON ai_runtime_terminal_outcomes TO livento_app;
```

There is deliberately no `DELETE` grant or policy: terminal evidence is never deleted through the application.
Column-level `UPDATE` plus the `ai_runtime_terminal_outcomes_guard` trigger keep the terminal core immutable
(even for the owner and superusers) and make cleanup monotonic. `ai_runtime_terminal_events` is append-only.

## Operations

* Identity limits: every identity part and command field is at most 255 bytes; tenant and business session must be
  UUIDs; the body is capped at 64 KiB; evidence refs at 512 bytes.
* `reconciled_at` stays `NULL` in this slice: the business state is not applied until step 3.
* Rollback: `migrate down 1` drops both tables and the two trigger functions. No other object depends on them.
* Redelivery of a record whose generation was superseded is still accepted as an idempotent replay if it is
  already stored; a new record for a superseded generation is rejected `stale_generation`.
