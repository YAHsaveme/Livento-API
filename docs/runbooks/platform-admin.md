# Platform administrator and read-only system dashboard (P0-FB-028)

The separate [script authoring settings capability](script-authoring-policy.md)
adds operator configuration writes through its own restricted settings login.
The dashboard reader and audit writer described below retain their original scope.

Service `platform-admin-service` (port 8013), route `GET /api/v1/platform-admin/dashboard`
through the gateway. **Default off** (`LIVENTO_PLATFORM_ADMIN_ENABLED=false`): the service
opens no database connection and every admin route answers 404. The gateway never exposes `/internal`.

## S1 image release

Use the verified digest from `release/platform-admin-service.image` as the
`image` for `platform-admin-service` in the existing S1 Compose override.
Verify that the rendered service uses that digest, preserve the current
environment and mounts, and follow the
[S1 rendering, health check, and rollback procedure](session-cost-rate-card.md).
The ECS Terraform plan uses the separate `ecs-image-refs.tfvars.json` artifact.

## Identity
- Separate operator JWT (HS256): own key (>= 32 bytes, different from `JWT_SECRET`), issuer
  `livento-platform-admin`, audience array `["livento-platform-admin-api"]`, `token_type` and
  `role` = `platform_admin`, no tenant. Max lifetime 15 minutes.
- Subjects must be listed in `LIVENTO_PLATFORM_ADMIN_SUBJECTS` (opaque UUIDs). Merchant tokens,
  including any merchant role, get 403; admin tokens are rejected by merchant routes.
- Issue a token from the operator workstation only:
  `LIVENTO_PLATFORM_ADMIN_ENABLED=true ... platform-admin-service -issue-token -subject <uuid> -ttl 5m`
  (prints to stdout; never paste into chat, tickets or commits).
- Sample decoded payload: `docs/testdata/platform-admin-claims.golden.json`.

## Database
Migration `000051_platform_admin_read_model` creates per-database non-login roles
(`platform_admin_read_*`, `platform_admin_audit_*`), aggregate-only views and an append-only
audit table. Create two separate LOGIN roles (no superuser/BYPASSRLS), grant each only its
non-login role, and set `LIVENTO_PLATFORM_ADMIN_READ_DATABASE_URL` / `..._AUDIT_DATABASE_URL`
(different DSNs). Startup is rejected if the reader has excessive privileges.
Every request is audited (allowed, denied, rate_limited, invalid_request) before data is read;
if the audit write fails the request returns 503.
Denied/anonymous/rate-limited events are admission-bounded (at most 50 rows/s globally, 20/s per source address, at most 2 concurrent writers) so a flood cannot exhaust the audit pool or table; excess events are counted in memory and recorded as one `denied_summary` row (`event_count`) per minute. Authenticated allowlisted reads keep their own 30/minute limiter and are never blocked by that bound. A final partial window is summarized on the next request after it elapses (lost if the process stops first).
Moderation counts include manual decisions and the chat gate's automatic terminal outcomes (`created` events with `automated=true`), never pending creations and never twice for one item.

## Query
`from`/`to` RFC3339 (default last 24h, max 31 days), `limit` 1..100 (default 25), `offset` 0..10000.
`measurement_scope` (`local|dev|real`) is configured, never guessed. Unknown/unsupported metrics
are `null` with a fixed reason; they are never shown as zero. Sample response:
`docs/testdata/platform-admin-dashboard.golden.json` (generated from the real handler by
`scripts/test-platform-admin-postgres.sh`; regenerate with `LIVENTO_028_UPDATE_GOLDEN=1`).

## Configured cost inputs (`dashboard.cost_inputs`)
Exactly four entries: `lemonslice_over_cap`, `llm`, `gpu`, `livekit`, unit `USD/minute`,
provenance `configured_estimate`. Set via
`LIVENTO_PLATFORM_ADMIN_COST_{LEMONSLICE_OVER_CAP,LLM,GPU,LIVEKIT}_USD_PER_MINUTE`.
- unset/empty: `availability=unknown`, `value=null`, reason `cost_input_not_configured`.
- finite number >= 0 (including `0`): `availability=available`, reason
  `operator_configured_estimate_not_observed_spend`.
- anything else makes startup fail when the feature is enabled. No defaults are invented.
These are operator estimates, not observed spend; the dashboard never derives actual spend or
margin from them (`margin`/`provider_cost_per_live_minute` stay unknown).

## Verification
`bash scripts/test-platform-admin-postgres.sh` (Docker, isolated random-port PostgreSQL, Go 1.26.7;
no skips allowed).

## Additive business metrics (028b)
Migration `000052_platform_admin_business_metrics` adds three restricted, security-barrier
projections. The reader still has no source-table, provider credential, identity payload or
business write access. Existing API/Web flags remain default off. Apply 52 after 51; rollback
52 before 51. Neither rollback deletes audit evidence.

- Activation cohort = workspaces created in the selected window. Recorded stages must follow
  creation → Facebook connection → Facebook session → validated first-broadcast evidence,
  before the window end (clamped to now). Second live means a distinct business session,
  not another generation. Until every first-live member has seven days of follow-up, or if
  a recorded live lacks a validated timestamp, repeat counts stay unknown. Current retained
  records do not prove deleted connection history or unrecorded provider activity.
- Live success denominator = recorded terminal **executions**, including canceled and failed.
  `ENDED` with normal end, merchant emergency end or entitlement exhausted is successful.
  Incident count = failed OR API-supervisor terminal, counted once. Exhaustion denominator
  = terminal executions that reached live. Median/p90 use the exact generation's validated
  first broadcast through terminal time; any missing coverage makes them unknown. These
  durations do not prove external safe-stop time, which remains unsupported.
- Granted, gross usage and signed adjustment minutes are ledger bookings in the window.
  Adjustments = credits minus debits, including negative values; they do not prove cash
  refunds. Utilization = gross usage / grants in that window, potentially above 100% when
  earlier credit is used. No grants means no utilization denominator.
- `LIVENTO_PLATFORM_ADMIN_LOW_BALANCE_THRESHOLD_MINUTES` has no default. Low-balance share
  uses recorded, previously granted wallets and all ledger entries before window end;
  balance must be strictly below the supplied threshold. Empty threshold is unknown.
  `business_top_merchants` returns at most five opaque merchant UUIDs and gross booked usage
  minutes in descending order (UUID breaks ties), independent of merchant pagination.
- `LIVENTO_PLATFORM_ADMIN_CREDIT_PRICE_USD_PER_MINUTE` has no default. All four configured
  cost rates are required for estimated cost per live minute. Estimated cost per successful
  live = sum of rates × gross booked usage / successful terminal executions in the window.
  Estimated margin = configured price × net booked usage − rates × gross booked usage.
  These are window accounting estimates: bookings and terminal results can concern different
  periods/sessions. They are neither observed provider spend nor paid revenue/margin.
  Missing price/costs/units, zero success denominator or numeric overflow stay unknown;
  explicitly configured zero is available. Negative estimated margin is valid.
- Orders, GMV, comment-to-order conversion, viewers per live and answered-comment rate remain
  unsupported without commerce/audience/per-comment attribution producers.

Shared fixtures `docs/testdata/platform-admin-{dashboard,business}.golden.json` are emitted by
real authenticated handlers against an isolated PostgreSQL fixture; the business fixture
includes six merchants, pagination-independent top five, generation-safe duration and configured
estimates. Web copies the exact bytes. No fixture is evidence of real provider operation.
