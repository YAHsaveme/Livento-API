# Credit packs v1

1 credit = 1 minute of billable AI livestream; storage and accounting use exact
milliseconds. There are **four paid packs**, plus an admin-only trial (the brief's
“5 packs” includes Free). Existing subscriptions/entitlements are unchanged.

| code | amount_vnd | live_credit_minutes | credit_validity_seconds |
| --- | ---: | ---: | ---: |
| day-30m | 49000 | 30 | 86400 |
| day-60m | 79000 | 60 | 86400 |
| week-420m | 499000 | 420 | 604800 |
| month-1800m | 1799000 | 1800 | 2592000 |

`GET /api/v1/customer/topups` retains the existing response envelope and fields:

```json
{"code":"day-30m","name":"Gói 1 ngày · 30 phút","amount_vnd":49000,"live_credit_minutes":30,"credit_validity_seconds":86400,"product_kind":"topup","checkout_enabled":true}
```

The duration is frozen on the payment order at checkout. The existing verified
PayOS settlement sets `paid_at` once; the existing leased/retried grant worker
sends the same `grant_key`, amount, `available_at=paid_at` and
`expires_at=paid_at+credit_validity_seconds` on every delivery. Delayed delivery
does not extend expiry. Replayed webhooks and lost grant acknowledgements never
create a second ledger entry or lot. Order/history JSON additionally exposes
optional `credit_validity_seconds`. Old pending orders retain NULL duration and
their unlimited grant payload, even when paid after rollout.

`GET /api/v1/workspaces/{tenantID}/live-credits/summary` (existing authenticated summary
route; see route registration) adds the following to its existing `unit: "ms"`
payload. The internal admin summary uses the same usage-service data.

```json
{
  "unit":"ms",
  "balance_ms":1500000,
  "granted_ms":1800000,
  "used_ms":300000,
  "outstanding_lease_ms":60000,
  "nearest_expires_at":"2026-10-26T07:30:00Z",
  "lots":[{"id":"uuid","granted_ms":1800000,"remaining_ms":1500000,"available_at":"2026-10-25T07:30:00Z","expires_at":"2026-10-26T07:30:00Z"}],
  "sessions":[],
  "last_adjustment":null
}
```

`balance_ms` is spendable, unexpired net credit, clamped at zero for customer
display. `lots` lists positive, currently available lots, FEFO ordered; unlimited
lots have `expires_at: null` and come last. `nearest_expires_at` is NULL if no
positive expiring lot remains. Historical granted/used totals do not subtract
expiry. Outstanding leases are informational; the UI must not subtract them a
second time. All timestamps are RFC3339; display in the browser's local timezone.
Missing new fields on an old API mean “expiry unknown”, never “unlimited”.

Every purchase is a separate lot. Unused minutes expire with that lot and are
not carried over or refunded. Millisecond billable windows are split at every availability/expiry boundary, skipping unusable/unknown time under the existing evidence policy.
Reconciliation rebuilds the session allocation projection, returning corrections
to the same original validity windows. Existing ledger rows are never rewritten.
Migration 000090 records each allocation as a half-open millisecond time segment
with its original lot. On correction, intersections with the new billable windows
keep that lot even if it has expired; removed time is refunded only to its original
lot, keeping the original expiry. Only previously unallocated time uses FEFO,
split at availability/expiry boundaries. Repeated settlement preserves per-lot
balances and allocations under the same tenant lock.

Historical allocations without time provenance are explicitly marked
`segment_tracking=false`; migration does not infer ranges or change balances.
Their aggregate amounts stay on the original lots when the total is unchanged.
On shrink, refund earliest-expiring original allocations first, conservatively;
only growth is allocated anew. Exact historical time-to-lot attribution cannot
be recovered. Pre-rollout `legacy_billed_ms` retains its unlimited baseline
correction behavior, and those sessions remain untracked. A zero-billed meter
captured by the new writer can start with complete segment tracking.
The pre-rollout net balance is captured once per tenant as an unlimited legacy
lot. All operations serialize with the existing tenant advisory lock and RLS.
Lease horizons account for expiry; existing exhausted-credit/final-lease/system
end behavior remains the stop mechanism. No new runtime stop mechanism or flag.

## Admin trial

Use the existing platform-admin credit-command create/dispatch/reconcile workflow:
`POST /api/v1/platform-admin/credit-commands` with
`{"tenant_id":"uuid","trial":true,"reason":"trial"}` grants exactly 10
minutes, with the default 14-day validity constant in `credit_commands.go`.
Optional `expires_at` (RFC3339) overrides expiry; ordinary manual grants may also
set it. A NULL expiry on an ordinary old grant preserves unlimited credit.
The default trial clock starts at the first durable dispatch, not draft creation;
dispatch/reconcile reuse that frozen clock and expiry. The operator
selects the approximately 12 trial accounts; there is no public Free checkout.

## Rollout / local verification

This release requires a coordinated write stop, not a rolling mixed-version deploy:

1. Pause checkout/admin dispatch and stop **all old usage-service,
   customer-service and platform-admin-service instances**, including workers and
   scheduled jobs. Wait for in-flight writes/transactions to finish. No old ledger
   writer may restart after this point.
2. Apply additive migrations 000089 and 000090 and the projection grants in the runbook.
   It seeds all four new packs with `is_active=false, checkout_enabled=false`
   and preserves the old catalog's flags. Reapplying it does not change sale flags.
3. Start the new usage-service, then new customer-service and platform-admin-service.
   Verify all running replicas use the expiry-aware build. Old pending orders
   retain their frozen unlimited-credit semantics.
4. Run the read-only ledger/lot check in the runbook. Stop cutover if it differs;
   investigate before opening sales. Do not rewrite ledger rows or blindly grant a delta.
5. Run `scripts/activate-credit-packs-v1.sql`. In one transaction it verifies the
   four pack definitions, enables them, then disables old topups. It is idempotent.
   Resume checkout and admin dispatch after the catalog check succeeds.

The first new usage transaction captures the final old ledger net balance and
meter baselines under the tenant advisory lock, in the same transaction as lot
reads/writes. All new grants/settlements maintain both projections atomically.
Stopping and draining every old writer before any new transaction makes another
legacy-delta synchronization unnecessary. **Mixed old/new ledger writers are
unsupported**: old grants after a snapshot are invisible to lots; old settlements
can also corrupt projection parity. The read-only check detects such divergence,
but does not repair it. Never roll back to an expiry-unaware usage binary after
new lots have been created. After 000090, rollback requires a segment-aware writer.
The down migrations deliberately retain credit,
orders, schema and history; it is a documented no-op, not a data rollback.

Allocation uses a whole-millisecond grid: availability rounds up, expiry rounds
down. The sub-millisecond edge is assigned to the next eligible lot (or legacy
net debt), preserving total billable milliseconds. Each settlement has a bounded
iteration guard and rebuilds idempotently. FEFO is computed at each boundary only for newly billable time.

The admin summary preserves `lots` and `nearest_expires_at` from usage-service,
including NULL expiry for unlimited credit. Admin `low_balance_merchant_share`
is a **current wallet snapshot**, independent of the selected historical usage
window: it uses available, unexpired lot remaining amounts, clamps debt to zero,
and falls back to ledger net only for accounts not captured yet. Historical
credit-granted/usage metrics retain their ledger definitions. Restricted admin
readers access the new security-barrier projection, never the underlying lot tables.

Postgres tests use loopback port **55432** and disposable local databases.
`LIVENTO_018_TEST_DATABASE_URL` is the superuser fixture URL;
`LIVENTO_018_TEST_APP_DATABASE_URL` is NOSUPERUSER/NOBYPASSRLS.
`LIVENTO_M3_TEST_DATABASE_URL` and `LIVENTO_M5_TEST_DATABASE_URL` are superuser
fixture URLs; M4 uses its own `livento_m4_test` database via
`LIVENTO_M4_TEST_DATABASE_URL` (or a fresh `livento_028_verify` with the full
migration chain), creates restricted roles and exercises concurrency.
Never point these fixtures at production. See the runbook for cutover checks.
