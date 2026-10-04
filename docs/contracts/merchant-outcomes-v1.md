# Merchant outcomes v1 (P0-FB-021 API) - DTO contract (DRAFT, default off)

Source: product-spec brief P0_FB_021 sections 3-4, C-TERMINAL-001, C-RESCUE-CMD-001. Fixtures: `testdata/merchant_outcomes_v1/*.json` (typed; the Web agent builds against them; changes are announced).

## Routes (public prefix, tenant auth, no `/internal`)
- `GET /workspaces/{tenantID}/ai-runtime/sessions/{sessionID}/outcomes?expected_generation=N`
- `GET /workspaces/{tenantID}/ai-runtime/sessions/{sessionID}/execution/commands/{commandID}?expected_generation=N`
- `GET /workspaces/{tenantID}/live-credits/summary` (existing; additive error code `LIVE_CREDITS_DISABLED` 503 vs outage `LIVE_CREDITS_UNAVAILABLE`... see note)
All responses: `Cache-Control: private, no-store`. No writes. Flag `LIVENTO_MERCHANT_OUTCOMES_ENABLED` (default false); capability `merchant.outcomes.v1`.

## Outcomes envelope `p0.merchant_outcomes.v1`
`{schema, identity{tenant_id,business_session_id,runtime_session_id,generation}, read_at, business_status, execution, terminal}`.
`execution` and `terminal` are sections: `{availability: available|not_recorded|unavailable|unsupported, data?, reason?}`. `data` only when available; never an empty object.
Terminal `data` (safe projection of C-TERMINAL core): terminal_record_id, terminal_phase, reason_code, failure_class, business_outcome, source, command_ref (always null in v1 output: actor ids not exposed), terminal_sequence, first_ai_broadcast, stop_requested_at, closing_started_at, ending_started_at, terminal_at, recorded_at, received_at, reconciled_at (null = not reconciled), cleanup{status,attempts,last_error_class}. Stripped: evidence_refs, cleanup.refs, record_hash, first_playable_evidence_id, any raw metadata/URLs.
Unknown/unsupported must never be rendered as zero/success; `not_recorded` is not ENDED.

## Errors `{error:{code,message,...}}`
401/403 auth (existing); 404 non-disclosing denial for foreign/unknown session; 409 `stale_generation` (+`current_generation`); 503 `MERCHANT_OUTCOMES_DISABLED` (flag off) vs 503 `MERCHANT_OUTCOMES_UNAVAILABLE` (enabled, dependency outage).
A durable terminal lookup failure inside a otherwise valid read is reported as `terminal.availability=unavailable` (200) when execution is readable; if nothing is readable, 503 UNAVAILABLE.

## Command envelope `p0.merchant_command_outcome.v1`
`{schema, identity, command_id, command, state: pending|not_recorded|unavailable|recorded, read_at, outcome}`; `outcome` (state=recorded) is the C-RESCUE outcome: command_id, command, requested_at, status applied|rejected (accepted shown as non-success), reason_code, result_at, sequence, effect, held. `pending` = claimed, no outcome yet. Only `status=applied` is success.
