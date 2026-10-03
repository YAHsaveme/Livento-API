# Failure supervisor (P0-FB-020)

Default OFF. The API watches every active P0 runtime session and fails it safely when the Runtime is lost,
broken, or its media/Live is gone. It never maps ENDED or CANCELED, never computes credits, never restores a session.

## Enable (ai-connector)

`LIVENTO_FAILURE_SUPERVISOR_ENABLED=true` needs `AI_RUNTIME_BASE_URL`, `AI_RUNTIME_ADMIN_TOKEN`, `STREAM_SERVICE_URL`,
`STREAM_SERVICE_WEBHOOK_SECRET` and `FAILURE_SUPERVISOR_SECRET` (health route), or the service refuses to start.
Optional: `LIVE_CREDIT_INTERNAL_SECRET` + `USAGE_SERVICE_URL` (liveness writes), `LIVE_CREDIT_ENFORCEMENT` (lease backstop).
Activation order: terminal storage (019) and the Live Credit lease (018) first, then the supervisor. Without the lease a
partitioned Runtime that returns is only fenced by the supervisor's retries.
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

The cap at the last liveness applies only when that liveness is trustworthy: the last write must be within
`LivenessTrustWindow` (5 min, DR-CONFIG-001) of the supervisor's detection time. If liveness writes failed (or never
happened) the cap is NOT applied and billing stays bounded by the lease limit: missing evidence never refunds valid usage.
Only the supervisor's own in-process writer may create `api_supervisor` terminal records; the Runtime-facing terminal route
answers 403 for that source. Migration 000050 also adds `p0_media_health_intervals.last_observed_at`: media fault freshness is
measured on the provider observation time, never on when the row was read.
