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
not carried over or refunded. Millisecond billable windows are split at lot
expiry, skipping unusable/unknown time under the existing evidence policy.
Reconciliation rebuilds the session allocation projection, returning corrections
to the same original validity windows. Existing ledger rows are never rewritten.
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

Apply additive migration 000089 before new binaries. Grant the usage database
login SELECT/INSERT/UPDATE on `live_credit_lot_accounts`, `live_credit_lots`,
`live_credit_lot_sessions`, and SELECT/INSERT/DELETE on
`live_credit_lot_allocations` (runbook contains SQL). Financial ledger grants stay
append-only. Deploy usage-service before customer-service and platform-admin,
so an old usage binary cannot silently ignore expiry. Web can precede API: it
hides legacy top-ups and tolerates missing expiry fields. Old paid subscription
rows remain available through legacy catalog endpoints; the new public pricing
surface shows minute packs only.

Postgres tests use loopback port **55432**, with a fresh `livento_018_*` database
and all migrations. Set `LIVENTO_M3_TEST_DATABASE_URL`,
`LIVENTO_018_TEST_DATABASE_URL`, `LIVENTO_018_TEST_APP_DATABASE_URL`; the latter is
a NOSUPERUSER/NOBYPASSRLS test login. Tests use existing repository fixtures.
Never point these fixtures at production. No production environment is changed
by this task.

Keep checkout and grant workers paused during the coordinated schema/service
rollout: migration 000089 activates the new catalog, so an old customer binary
must not sell or grant new packs during that window. Resume after usage-service,
customer-service and platform-admin all understand expiry. Do not roll back to
an expiry-unaware usage binary once timed packs have been sold.
