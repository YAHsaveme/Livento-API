# Failure supervisor (P0-FB-020)

Default OFF. The API watches every active P0 runtime session and fails it safely when the Runtime is lost,
broken, or its media/Live is gone. It never maps ENDED or CANCELED, never computes credits, never restores a session.

## Enable (ai-connector)

`LIVENTO_FAILURE_SUPERVISOR_ENABLED=true` needs `AI_RUNTIME_BASE_URL`, `AI_RUNTIME_ADMIN_TOKEN`, `STREAM_SERVICE_URL`,
`STREAM_SERVICE_WEBHOOK_SECRET` and `FAILURE_SUPERVISOR_SECRET` (health route), or the service refuses to start.
Required: `LIVE_CREDIT_ENFORCEMENT=true` (lease backstop), its credentials including `LIVE_CREDIT_INTERNAL_SECRET`,
and `AI_EXECUTION_TERMINAL_ENABLED=true` with `AI_EXECUTION_TERMINAL_SECRET`. Startup refuses missing prerequisites.
`USAGE_SERVICE_URL` selects the usage endpoint. Enable the Runtime's own 018 lease enforcement and 019 terminal producer too.
Activation order: terminal storage (019) and the Live Credit lease (018) first, then the supervisor. Without the lease a
partitioned Runtime that returns cannot be safely fenced after the supervisor abandons Stop; this configuration is forbidden.
Set the same `LIVENTO_FAILURE_SUPERVISOR_ENABLED` on ai-connector, usage-service and stream-service: every supervisor behaviour in the
other two (liveness route, terminal-aware leases and settlement, media-health route, Live-gone interval, READY dead path) is inert
without it. Migration 000050 makes a supervisor terminal mark its meter dirty, so a late decision re-settles a finalized meter and
appends an adjustment credit. Grants: the usage-service role needs `GRANT SELECT ON ai_runtime_terminal_outcomes` (see
live-credit-ledger.md); without it settlement and leases FAIL loudly (startup logs an ERROR) rather than charge more. stream-service needs `P0_MEDIA_JOIN_ENABLED` for media faults.

Temporary DR-CONFIG-001 defaults are the `FAILURE_SUPERVISOR_*` variables read in `cmd/ai-connector-service/main.go`
(scan 10 s; lost 90 s; unhealthy 120 s; media 120 s; platform 180 s; Live gone 30 s; starting 15 min; orphan 120 s;
fence and notify 12 attempts, backoff 5 s to 5 min).

## Operate

`GET /internal/v1/failure-supervisor/health` with `X-Livento-Internal-Secret: $FAILURE_SUPERVISOR_SECRET` returns the
counters. `stuck_sessions > 0` or an ERROR line with `audit=failure_supervisor outcome=stuck` means a step keeps failing
(business callback or Runtime stop): fix the dependency, the step then completes by itself. `outcome=fence_abandoned`
means the Runtime could not be reached to be stopped and its row was marked failed (`last_error` = the class).

## Known limits (follow-up)

A stale platform observation is only a gauge (`platform_unknown`), never a failure. Cleanup results of the media join are not yet mirrored into the terminal record's `cleanup`; the Runtime-side bounded
tick errors and classified provider faults (R1) and the merchant display (021) are separate tasks.

## Billing bound for a lost Runtime

The cap at the last liveness applies only when liveness was written CONTINUOUSLY up to the fault: the supervisor's first
conclusive fault observation (the record's `terminal_at`) must be 0 to 90 s (`LivenessContinuityTolerance`) after the last
`last_liveness_at`. A larger gap means liveness writes failed while the Runtime may have kept broadcasting; a negative gap
(liveness after the fault was first seen) is never trusted. In both cases the cap is NOT applied: billing stays bounded by
the lease limit and the unproven window stays billed. Trade-off: this can over-charge a genuinely dead Runtime when
liveness writes failed; flag such sessions for an operator adjustment (an append-only adjustment credit). Missing evidence
never refunds valid usage.

Only the supervisor's own in-process writer may create `api_supervisor` terminal records; the Runtime-facing terminal route
answers 403 for that source.

## Media fault evidence

Migration 000050 (idempotent, `SET LOCAL lock_timeout`, re-runnable) adds `p0_media_health_intervals.last_observed_at`.
With the flag on, unhealthy ingest / egress faults are timed by the provider read each monitor tick returned. The Live-gone
fact is a STORED terminal binding state: its observation time is the binding's own `updated_at` (never advanced by re-reads,
never restamped by a failing read) and the supervisor decides on time-in-state (grace and recheck gap). A changed fault
reason closes the old interval and opens the new one in one transaction. With the flag off the media repository write path is
the pre-P0-FB-020 one (`INSERT ... ON CONFLICT DO NOTHING`).

## Cleanup mirror (020 A4)

The enabled supervisor also keyset-pages P0 mappings after runtime retirement, then reads the exact tenant/runtime/generation terminal. Stream media-health must report the requested generation. Missing, malformed, stale or unreadable data remains unknown. The secret-gated health snapshot exposes separate informational `cleanup_checked`, `cleanup_errors`, `cleanup_pending` and `cleanup_failed_observations` counters; active failure counters retain their existing meaning. Unknown/pending work keeps bounded exponential retry/backoff and emits a stuck audit; the media join remains the owner of provider retries and exhaustion.

The cleanup-only transaction locks the existing terminal row and preserves its phase, reason, source, timestamps and canonical hash. Independent Runtime/API attempt counters merge by maximum. Definitive egress `stopped`/`absent` and platform `ended`/`not_published` refs fill once; provisional `error` and `delegated` values are never frozen as proof. Same-attempt new refs receive distinct idempotent audit events. A late definitive cleanup failure may advance succeeded to failed without rewriting an ENDED business outcome.

Runtime cleanup succeeded describes its own teardown. Missing API refs still mean unknown; this mirror never downgrades succeeded to pending/retrying or invents API success from that status. No new route, capability, flag or activation is introduced; the existing supervisor flag remains default off. Local PostgreSQL/fake-provider evidence does not establish023 real-service acceptance.

Historical cleanup runs in a separate worker so provider timeouts cannot delay active failure detection. Each batch has the configured ReadTimeout as a total deadline, handles at most one PageSize page with configured Concurrency, and resumes after the last scheduled mapping. Exhausted paging starts a new pass; restart begins from the first mapping. Final observations are idempotently re-read, never inferred from a local cache.
