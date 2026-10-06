# Platform administrator and read-only system dashboard (P0-FB-028)

Service `platform-admin-service` (port 8013), route `GET /api/v1/platform-admin/dashboard`
through the gateway. **Default off** (`LIVENTO_PLATFORM_ADMIN_ENABLED=false`): the service
opens no database connection and every admin route answers 404. The gateway never exposes `/internal`.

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
