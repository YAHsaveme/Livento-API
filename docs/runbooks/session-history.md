# Merchant session history (M6, API part)

UX batch 1 (2026-10-23): the list order, the `[from,to)` filter, summary and keyset cursor use one immutable clock,
`created_at`: it never changes when a session is scheduled, prepared, goes live or ends, so rows cannot move between
pages. `display_at` and `time_kind` are labels only (finished sessions that went live: actual end; pre-live failed or
canceled: actual end or creation; live: actual start; scheduled: the schedule; otherwise creation). The fake
`scheduled_start_at` of manual sessions never orders or filters anything; `updated_at` is never used. Date boundaries
are RFC3339 instants (Studio sends midnight +07:00 to next midnight +07:00), meaning "sessions created that day".
Cursors are versioned (`v2`): a cursor from the previous API returns 400 `HISTORY_CURSOR_STALE` ("Danh sách đã được cập
nhật, hãy tải lại."); the current Studio shows its generic load error with retry and a reload starts at page one.
No migration and no new index: the page query filters one tenant (a few dozen to hundreds of rows today) and may seq-scan;
add an index on `(tenant_id, created_at DESC, id DESC) WHERE status <> 'draft'` with CREATE INDEX CONCURRENTLY outside a
transaction when the table grows. No historical data is rewritten.

Read-only and additive: one new route in stream-service, one index migration (`000058`, additive), no flag (the Web page comes later behind
`VITE_SESSION_HISTORY_ENABLED`). Rolling the service back removes the route and nothing else.

## Route
`GET /api/v1/workspaces/{tenantID}/streams/history?from&to&status&limit&cursor`, any member of the workspace
(`WorkspaceContext` refuses other tenants with 403). See the OpenAPI entry for the response.

## Where every field comes from
| Field | Source | When it is `null` / unknown |
|---|---|---|
| title, status, times | `stream_sessions` | `started_at` / `ended_at` null until the session really started / ended |
| `duration_ms` | `actual_end_at - actual_start_at` | either time missing, or end before start |
| `page_name` | `platform_connections.account_name` through `platform_connection_id` | no connection recorded |
| `end_reason` | newest `ai_runtime_terminal_outcomes` row (`reason_code`, `failure_class`) | no terminal record: `unknown` for a finished session, `not_ended` otherwise |
| `credit_used_ms` | `SUM(live_credit_session_meters.billed_ms_total)` for the session | no meter row (Live Credit off, or the session never billed) |

Never measured, so never returned: viewers, orders, revenue, per-comment answers (`not_measured` in the summary).

## End reasons
`normal_end`, `merchant_emergency_end`, `entitlement_exhausted`, `pre_live_cancel` come straight from the terminal
record. `execution_failed` is split by `failure_class` into `system_error` (runtime_lost, runtime_error),
`platform_error`, `media_error`, `control_lost`, `safety_stop`, `cleanup_error`. Any value this code does not know
(a reason added later) is `unknown`, never an invented phrase. Labels and next steps are Vietnamese and never expose
internal codes or providers.

## Summary rules
Same window and filter as the list. `normal_end_rate` = normal ends over finished sessions that have a terminal
record, not counting cancels before going live; `null` when there are none. `live_duration_ms` and `credit_used_ms`
sum only sessions that have the measure and are `null` when none do; `duration_unknown_sessions` (a started session with no usable end, including one still live) and
`credit_unknown_sessions` say how many started sessions lacked it, so a total is never shown as complete when it is not.

## Safety
* Every query filters by `tenant_id`, and runs in a read-only transaction that also sets `app.current_tenant`, so
  row-security policies on the meter, terminal and connection tables apply and pass for a non-owner login (tested).
* Migration `000058` adds `idx_stream_sessions_history (tenant_id, COALESCE(actual_start_at, scheduled_start_at) DESC, id DESC) WHERE status <> 'draft'`, which matches the page query's predicate and order (a test proves the planner can use it).
* The window is capped at 366 days and a page at 100 rows; the cursor is keyset `(sort time, id)` so a session that
  starts while the merchant pages through never shifts or duplicates rows.

## Verification
`scripts/test-m6-postgres.sh` (disposable PostgreSQL, all migrations): tenant isolation, reasons, credit, null for
missing data, stable paging with ties, filters narrowing list and summary alike, and a non-owner login under RLS.
After deploy, compare with the sessions run on 15-16/10 (session 632ca13f ended normally, about 2 minutes) and the
ledger: `credit_used_ms` must equal the meter's `billed_ms_total`.
