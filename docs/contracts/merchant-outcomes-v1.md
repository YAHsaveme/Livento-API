# Merchant outcomes v1 (P0-FB-021 API) - DTO contract (default off)

Source: product-spec brief P0_FB_021 sections 3-4, C-TERMINAL-001, C-RESCUE-CMD-001.
Fixtures: `testdata/merchant_outcomes_v1/*.json` are the exact HTTP bodies of the real handlers (a Go test fails if they drift; regenerate with `UPDATE_MERCHANT_OUTCOMES_FIXTURES=1 go test ./internal/delivery/http -run FixturesAreReal`). The Web slice builds against them.

## Flags and capability (all default OFF)
- API (`ai-connector-service`): `LIVENTO_MERCHANT_OUTCOMES_ENABLED=false`. Off: both routes answer `503 MERCHANT_OUTCOMES_DISABLED` and do no store or Runtime work; the capability is not advertised.
- On: `GET .../ai-runtime/sessions/{id}/execution` additionally lists `merchant.outcomes.v1` in `data.capabilities.available` (appended after the Runtime's own list; the Runtime list is never mutated).
- `usage-service`: the same variable only makes a *disabled* Live Credit summary answer `503 LIVE_CREDITS_DISABLED` instead of a bare 404. It enables nothing else.

## Routes (existing public prefix, tenant auth, no `/internal`; no new nginx/gateway location)
- `GET /workspaces/{tenantID}/ai-runtime/sessions/{sessionID}/outcomes?expected_generation=G`
- `GET /workspaces/{tenantID}/ai-runtime/sessions/{sessionID}/execution/commands/{commandID}?expected_generation=G`
- `GET /workspaces/{tenantID}/live-credits/summary` (existing; additive disabled code, see below)

Any workspace member may read (as for `GET .../execution`); POST command authorization is unchanged. All responses use the repository envelope `{success, data|error, request_id}`; the outcomes/command GETs (including the DISABLED 503) set `Cache-Control: private, no-store`. No GET writes anything (no Claim, no terminal/lifecycle/ledger write, no replay mark, no `recordExecutionEvidence`).

## Outcomes `data` = `p0.merchant_outcomes.v1`
`{schema, identity{tenant_id,business_session_id,runtime_session_id,generation}, read_at, runtime_session_status, business_status, execution, terminal}`.

- Identity is the API-bound identity from the tenant-scoped runtime session; the caller's `expected_generation` is only a pin (mismatch = 409).
- `business_status` is an availability-tagged section holding the stream-service business session status (`stream_sessions.status`: draft/scheduled/preparing/ready/live/paused/ending/ended/canceled/failed), read independently through a tenant-scoped, read-only lookup of `stream_sessions` only (no host-config/startup-eligibility join, so a rotated or archived host config does not hide it). A read failure or an unrecognized value => `unavailable` (reason `business_store_unavailable` / `unrecognized_status`), never guessed from the terminal; no reader wired => `unsupported`. A business section failure alone does not fail the request. Show it NEXT TO `terminal`: terminal ENDED/FAILED/CANCELED with `reconciled_at: null` while `business_status` is still `live` is reconciliation lag/conflict and must be displayed as such (see `terminal_ended.json`).
- Output hardening: every string field in the projection is an explicit enum (phase, reason_code, failure_class, business_outcome, source, cleanup.status, `cleanup.last_error_class` in {cleanup_retry, cleanup_failed}, command, command status, effect, business status). Any unrecognized stored or Runtime-supplied value is replaced by the neutral `"unknown"` (never echoed); clients must render `unknown` neutrally. `terminal_record_id` is derived from the identity, not copied.
- `runtime_session_status` is ONLY the API's AI-runtime session row status (not the business status, not reconciliation).
- Each section is `{availability: available|not_recorded|unavailable|unsupported, data?, reason?}`. `data` exists only when `available`; `reason` is a safe machine code only (`terminal_store_unavailable`, `identity_mismatch`, `runtime_unreachable`, `runtime_error`).
- `terminal`: `available` (durable record read by tenant RLS `GetTerminal(tenant, session, generation)`, independent of Runtime), `not_recorded` (successful lookup, no record; NOT ended), `unavailable` (store error or record bound to another identity), `unsupported` (no terminal reader wired).
- `terminal.data`: terminal_record_id, terminal_phase, reason_code, failure_class, business_outcome, source, terminal_sequence, first_ai_broadcast, stop_requested_at, closing_started_at, ending_started_at, terminal_at, recorded_at, received_at, reconciled_at (null = reconciliation not confirmed), cleanup{status, attempts, last_error_class}. Never exposed: command_ref/actor ids, record_hash, evidence_refs, first_playable_evidence_id, cleanup.refs (provider refs), raw metadata, URLs.
- `execution`: live Runtime state via a pure read (not the reconciling `GET .../execution`): `data` = phase, sequence, runtime_ready, first_ai_broadcast, healthy (null = unknown), terminal_reason?, hold (null = unknown; `held` true/false only when the Runtime reported it). Unreadable Runtime => `unavailable` while a durable terminal stays `available`.
- Both unreadable (terminal store error and no Runtime data) => the request fails `503 MERCHANT_OUTCOMES_UNAVAILABLE` (an outage, never a fact).

## Errors (`{success:false, error:{code,message}}`)
| Status | Code | Meaning |
|---|---|---|
| 400 | VALIDATION_ERROR | missing/over-long (128) expected_generation or command id |
| 401/403 | existing | auth / tenant role (unchanged) |
| 404 | AI_RUNTIME_SESSION_NOT_FOUND | foreign, unknown or inaccessible session (non-disclosing, existing code) |
| 409 | stale_generation | body also has `data.current_generation`; nothing else is read |
| 501 | UNSUPPORTED_CAPABILITY | session has no execution contract |
| 503 | MERCHANT_OUTCOMES_DISABLED | flag off |
| 503 | MERCHANT_OUTCOMES_UNAVAILABLE | enabled, dependency outage (raw error text never returned) |

Live Credit summary: flag on + `LIVE_CREDIT_ENABLED` off => `503 LIVE_CREDITS_DISABLED` (behind auth and the tenant check). A summary failure while enabled keeps the existing `500 LIVE_CREDIT_INTERNAL_ERROR`, so outage and disabled are distinguishable by code. Without the flag the pre-021 behavior (no route, 404) is unchanged. The summary is tenant-wide: its `last_adjustment` must not be shown as belonging to the selected session.

## Command `data` = `p0.merchant_command_outcome.v1`
`{schema, identity, command_id, command?, state, read_at, outcome}`; `state`: `pending` (claimed, no recorded outcome; never applied/rejected), `not_recorded` (no such command id for this full identity), `unavailable` (audit read failed or not wired), `recorded`. `outcome` (only when recorded): command_id, command, requested_at, status (`applied`|`rejected`; `accepted` is never recorded), reason_code?, result_at, sequence?, effect?, held?. Actor ids are never exposed. Only `status=applied` is success. Lookup is by tenant + session + generation + runtime session + command id, so another session's/generation's command id is `not_recorded`.

## Not provided (explicit non-claims)
- No per-comment received/routed/selected/spoken chain: the audited execution/terminal/credit routes carry no such stage evidence, so it is `unsupported`/unknown. Nothing is invented; the Web slice must show unknown.
- No viewers/orders/revenue projection (unsupported).
- No billing, adjustment or session-correlated credit data here; use the existing live-credit summary.
