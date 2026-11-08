# Live Credit ledger (P0-FB-018 slices S1-S4, disabled)

Briefs and contracts: P0-FB-018 implementation brief, C-USAGE-EVIDENCE-001, C-RESCUE-CMD-001, C-TERMINAL-001.
Migration `000049_live_credit_ledger` (renumber at merge if the chain moved, Parallel Lanes 2.5).
Service: `usage-service`. This slice derives billable AI-live time from durably stored Runtime evidence, keeps an
append-only ledger in **exact milliseconds**, and issues bounded budget leases. It does **not** touch the vendor
COGS ledger (`billing_usage_*`), the USD budget guard, `ConsumeEntitlement`, ai-connector, the Runtime or the Web.

## Status: DISABLED

| Variable | Default | Meaning |
|---|---|---|
| `LIVE_CREDIT_ENABLED` | `false` | Master switch. Off: no worker runs, no route is mounted (404), no Live Credit table is read or written. |
| `LIVE_CREDIT_INTERNAL_SECRET` | empty | Secret for the internal routes (`X-Livento-Internal-Secret`, constant-time compare). Empty refuses every call with 503. Dedicated, not `BUDGET_INTERNAL_SECRET`. |
| `LIVE_CREDIT_BILLING_START_ENABLED` | `false` | Gate on **charging**. While false nothing is ever charged, whatever the evidence. Enforcement accrual (the upper bound) still runs so a lease can never be over-granted. |
| `LIVE_CREDIT_CLOSING_RESERVE_MS` | `120000` | **Confirmed by Anh 2026-10-03.** It moves the stop point. Kept back from every non-final lease; the size of the final lease. |
| `LIVE_CREDIT_LEASE_MS` | `60000` | Lease length. DR-CONFIG-001 implementation default. |
| `LIVE_CREDIT_RECONCILIATION_WAIT` | `10m` | Bounded wait before an unresolved sequence gap (H4), a missing corroboration (H5), or an unbound runtime session is decided. |
| `LIVE_CREDIT_HEALTH_STALENESS_MS` | `60000` | Ok-observation horizon for UNKNOWN media/platform time (below). **Confirmed by Anh 2026-10-03.** `0` disables the UNKNOWN subtraction. |
| `LIVE_CREDIT_POLL_INTERVAL` / `LIVE_CREDIT_INTAKE_BATCH` | `10s` / `100` | Worker cadence and rows per pass. |

Grace cap is **0** (disabled, H3) and is not configurable in this slice: there is no unbilled-grace accounting.

Do not enable in any environment until Main Management records activation. Activation needs all of: Runtime 017
advertising `usage.evidence.v1`; Runtime 016 advertising `command.end` and `command.emergency_end`; the 010 media
evidence live (see "Media evidence" below); and FLAG-018-1 recorded (S5/S6). The closing reserve (120000 ms) is
confirmed by Anh (2026-10-03). Never enable enforcement against a Runtime that cannot honor the lease, and never bill from the Runtime
row alone.

## Human-decision points as decided by Main Management

| Point | Decision implemented |
|---|---|
| H1 credit conversion and rounding | The ledger stores **exact milliseconds**. No credit conversion, no rounding, no price. Instants are truncated to whole milliseconds on input and never rounded afterwards. The summary route returns `unit: "ms"`. |
| H2 entitlement source | Only auditable test `grant` entries through `POST /internal/v1/live-credits/grants`, which records the acting principal (`actor_id`) and the `reason`; idempotent on `grant_key`. No plan catalog, no `ConsumeEntitlement`. |
| H3 grace cap and closing reserve | Grace cap 0. Closing reserve is a configuration value, default 120000 ms, confirmed by Anh 2026-10-03. |
| H4 unresolved sequence gap | After the reconciliation wait, time after an unresolved gap is not charged and is recorded as one audited zero-amount adjustment, reason `unbilled_missing_evidence`. If the gap fills later, the settlement charges the rest (cumulative). |
| H5 missing corroboration | API media evidence without the Runtime `first_ai_broadcast` row, or the reverse, charges nothing; after the wait one zero-amount `missing_corroboration` adjustment is written. Two different `media_evidence_id` values charge nothing and write `media_evidence_mismatch` at once. |
| H6 Runtime behavior at lease expiry | Runtime side (S6). Not in this change. The API side never renews a lapsed lease (`lease_expired`) and bills nothing after the last lease's expiry. |
| H7 Hold | Always billable while `ai_live`. `hold_*` evidence changes nothing. |

## How it works

* **Intake (D2).** `live_credit_pending_evidence_v1(limit)` (SECURITY DEFINER) lists `webhook_events` rows with
  `source='ai_runtime'`, `event_type='ai.execution.usage_evidence'`, `signature_valid=true`, **any** status, that
  have no `live_credit_evidence_intake` row (anti-join, no timestamp cursor). Unsigned rows are never read. Each
  row is validated (schema, tenant equality body/identity/row, event id equals the row's, `interval_id` and
  `event_id` recomputed with the contract's length-prefixed SHA-256, `occurred_at` equals `timestamp`, a
  kind/interval/boundary table) and bound to the identity the API holds (`live_credit_bind_v1(runtime_session_id)`).
  Result statuses: `accepted`, `duplicate` (same fact again), `conflict` (a different fact for the same
  `(identity, interval_id, boundary)` or a reused `usage_sequence`; logged at warn level, never billed), `stale`
  (not the current generation), `invalid` (including a runtime session that belongs to another tenant). A row
  for a runtime session the API has not yet bound is retried until the wait elapses, then `stale`.
  A row that is skipped (not bound yet) or fails is deferred through `live_credit_defer_evidence_v1(uuid)`
  (migration 000094, table `live_credit_evidence_retry`): it is hidden from the pending scan for 5 s, then
  10/20/40 s and at most 60 s per further attempt, so waiting rows never hold later rows back. Deferral never
  decides or drops a row; once due it is read and decided exactly as before. Each deferral first deletes up
  to 100 retry records that no longer delay anything (the row was decided, or it was not deferred for a day).
  `unusable_ended` repeats its start's interval id but the start's `execution_sequence` is not on the end row, so
  that one id cannot be recomputed from the row; the end only counts when it pairs with an accepted start.
* **Settlement (D3).** Per identity, under `FOR UPDATE` on the meter, `Billable(evidence, media, now)` (a pure
  function, injected clock) gives a lower bound (the charge) and an upper bound (enforcement). `delta = lower -
  billed_ms_total`: positive appends a `usage` debit, negative an `adjustment` credit with reason
  `late_evidence_correction`. The key is `lcs:` + SHA-256 over the identity, the previous billed total, the new
  total and `settled_through`. The brief's formula omitted the previous total; it is included so a total that
  recurs after a correction cannot collide with an earlier key. Audit entries (zero amount) are keyed per
  identity and reason.
* **Lease (D4).** `POST /internal/v1/live-credits/leases` (identity + `request_key`, optional `final`). Under a
  per-tenant advisory lock it settles the identity through now and grants `min(lease_ms, available -
  closing_reserve)`, where `available = credits - debits - sum(upper-bound unsettled accrual of every open session
  of the tenant) - sum(remaining time of the other sessions' active leases)`. Concurrent sessions of one tenant
  therefore cannot overspend. `final: true` grants `closing_reserve + grace_cap`. A denial is HTTP 200
  `decision: denied` with a reason (`entitlement_exhausted`, `session_closed`, `lease_expired`,
  `final_lease_issued`). A stale identity is `409 stale_generation`. A retried `request_key` returns the same lease.
  Nothing is charged or accrued after the last lease's expiry.
* **Summary.** `GET /api/v1/workspaces/{tenantID}/live-credits/summary` (JWT, tenant membership): balance, granted,
  used, outstanding lease time, the 20 most recent session meters with their stop reason, and the last adjustment.

## Media evidence (the 010 port)

`usecase.LiveCreditMediaSource` is the port. The Postgres implementation reads the 010 projection
`p0_media_evidence_v1` (media_evidence_id, first_broadcast_at, merged with 000046) and the API-owned
`p0_media_health_intervals` (media/platform unusable intervals). Billing start needs **both** this row and the
Runtime `first_ai_broadcast` row with the same `media_evidence_id`; the start instant is the API's
`first_broadcast_at`. Test double: `fakeMedia` in the usecase tests.

UNKNOWN health time (Main Management decision): missing health evidence is never proof of billable health.
The **charge** (lower bound) subtracts recorded unusable intervals **and** UNKNOWN windows. 010 keeps only the
**latest** `media_last_ok_at` / `platform_last_ok_at`, so 018 keeps the history itself: every settlement samples the
current values and appends each distinct one to `live_credit_health_observations` (append-only, deduplicated on
value). **Coverage per source is the union of `[ok_i, ok_i + LIVE_CREDIT_HEALTH_STALENESS_MS]` over every recorded
observation; live time outside the union is UNKNOWN and is not charged**, including the head before the first
observation. A source never observed is unknown throughout; the staler of the two sources decides; `0` disables
the subtraction. A fresh observation therefore never makes the gap behind it chargeable (observations at 0 and
300 s with a 60 s horizon leave 60-300 s unknown). The **enforcement upper bound never subtracts UNKNOWN time**
(no free continuation). All of it is in the pure `Billable` function on the injected clock.

* **Sampling dependency:** the history is only as dense as the settlement sweeps. The worker runs every
  `LIVE_CREDIT_POLL_INTERVAL` (default 10 s) and settles every open meter each pass; the poll interval must stay well
  below the staleness horizon. A missed intermediate observation can only make the charge lower (safe). A sweep that
  is down for longer than the horizon leaves that time unknown, which is the safe direction.
* Direction of corrections: a later sample covers only its own `[ok, ok + horizon]` window and appends a new `usage`
  debit for it (history untouched). A newly recorded unusable interval makes the charge shrink, appended as a
  `late_evidence_correction` credit. Both directions are append-only.
* A meter whose charge was reduced by UNKNOWN time stays open for the reconciliation wait after the session end so a
  late sample can still settle.
* Limits: the Runtime evidence of C-USAGE-EVIDENCE-001 v1 has no periodic ok observation (only `unusable_ended`),
  so Runtime-side UNKNOWN time cannot be derived: it needs a Runtime heartbeat kind (a 017 amendment). Until then
  the Runtime side subtracts recorded `unusable` intervals only.
* `LIVE_CREDIT_HEALTH_STALENESS_MS` default 60000 is confirmed by Anh (2026-10-03).
  Billing start stays gated off by default.

## Consistency rules (review fixes)

* **Per-tenant serialization.** Lease issuance and every standalone settlement take the same per-tenant advisory
  lock (`pg_advisory_xact_lock(hashtextextended(tenant, 19))`) before reading any balance, accrual or lease, under
  READ COMMITTED. Lock order is always tenant lock first, then the meter row (`FOR UPDATE`, one identity per
  transaction, so no ordering among meters is needed). Intake takes only a per-identity advisory lock and then the
  meter row; it never waits for the tenant lock, so no cycle exists. Credit packs v1 grants also take the tenant
  lock before capturing/reading lots and appending ledger/lot credit atomically. A lease can therefore never read
  a balance that excludes a settlement that finalized between its reads.
* **Finalization.** A meter finalizes only when the evidence ended the session, no sequence gap is open, the start is
  decided (corroborated, mismatched, or the reconciliation wait elapsed, at which point the H5 audit is written), and
  no UNKNOWN-time reconciliation is pending. Corroboration arriving before the deadline is processed.
* **Dirty meters.** An accepted intake row sets `needs_settle` on its meter in the same transaction (reopening a
  finalized meter); the settlement that reads it clears it. The open-meter sweep selects unfinalized or dirty meters,
  so a crash between intake and settlement never loses late evidence.
* **Clock.** The injected clock is read inside the transaction after the tenant lock, and a settlement never
  settles through a time earlier than the meter's `settled_at` (the clock of the last committed settlement), so a
  delayed settler cannot move `settled_through` backwards, append a spurious correction credit or reopen a
  finalized meter.
* **No second connection under the lock.** The other open sessions' media evidence is read through the same
  transaction that holds the tenant lock; a pool of any size cannot self-deadlock on it.
* **Unresolved gaps are decided.** Past the reconciliation wait an unresolved sequence gap writes the H4 audit and
  finalizes the meter, drops its upper bound (it no longer holds the tenant's entitlement) and denies further leases
  for it (`evidence_gap_unresolved`). A gap filled later still settles: the late row marks the meter dirty.
* **Settlement key.** `lcs:` hashes the identity, a per-meter settlement counter (`settle_seq`, bumped when a
  settlement appends an entry), the previous total, the new total and `settled_through`, so totals that recur after
  correction cycles never collide.
* **Poison rows.** The parser rejects fields wider than the intake columns (`reason_code` 64, `health_source` 16 and
  enum-checked) as `invalid`; a row the database refuses anyway (SQLSTATE class 22/23) is recorded `invalid` with
  `rejected_by_database_<code>`; any other per-row failure is logged and counted (`Failed`) and the batch continues,
  so one row can never block every tenant's intake.
* **TRUNCATE.** The intake, ledger and observation tables also carry statement-level BEFORE TRUNCATE triggers. The
  test cleanup uses a superuser session in `session_replication_role = replica` and `DELETE`; nothing in production
  may do this.
* **Closure.** Lease issue/renew is denied (`session_closed`) as soon as the evidence shows `phase:ending` or a
  terminal at or before now, independent of accounting finalization.

## Database

* Tables: `live_credit_evidence_intake`, `live_credit_health_observations` (append-only), `live_credit_ledger_entries` (append-only trigger,
  `prevent_billing_usage_mutation()`), `live_credit_session_meters`, `live_credit_leases`.
  Functions: `live_credit_pending_evidence_v1`, `live_credit_bind_v1`, `live_credit_open_meters_v1`
  (`SECURITY DEFINER`, pinned `search_path`, `EXECUTE` revoked from `PUBLIC`).
* RLS on `app.current_tenant`: ledger and leases are also `FORCE`d. Intake and meters are `ENABLE`d only,
  because the cross-tenant scan functions run as the migration role and must read them across tenants. As in
  `terminal-outcomes.md`: `app.current_tenant` is a settable setting, so RLS guards against a missing `WHERE`, not
  against a role that can run arbitrary SQL. Use a non-superuser, non-`BYPASSRLS` role for the service.
* The definer functions run as their owner, which must be able to read `webhook_events` and `ai_runtime_sessions`
  without RLS (the migration role that owns them). The migration creates no roles and issues no grants. If the
  service role is not the migration role, grant exactly:

```sql
GRANT SELECT, INSERT ON live_credit_evidence_intake, live_credit_ledger_entries,
      live_credit_health_observations TO <usage_role>;
GRANT SELECT, INSERT, UPDATE ON live_credit_session_meters, live_credit_leases TO <usage_role>;
-- Credit packs v1 (migrations 000089 and 000090): allocation projection, not the append-only financial ledger.
GRANT SELECT, INSERT, UPDATE ON live_credit_lot_accounts, live_credit_lots, live_credit_lot_sessions TO <usage_role>;
GRANT SELECT, INSERT, DELETE ON live_credit_lot_allocations, live_credit_lot_allocation_segments TO <usage_role>;
GRANT EXECUTE ON FUNCTION live_credit_pending_evidence_v1(integer), live_credit_bind_v1(text),
      live_credit_open_meters_v1(integer) TO <usage_role>;
-- Migration 000094 (evidence retry schedule). Without it the worker logs "live credit intake defer failed"
-- and undecided rows are re-read every pass, as before 000094.
GRANT EXECUTE ON FUNCTION live_credit_defer_evidence_v1(uuid) TO <usage_role>;
GRANT SELECT ON p0_media_evidence_v1, p0_media_sessions, p0_media_health_intervals TO <usage_role>;
-- P0-FB-020 (failure supervisor): settlement bounds an identity the supervisor declared lost at its
-- last liveness. Without this grant the bound is simply not applied (billing is then bounded by the
-- lease limit only) and nothing fails; grant it before enabling LIVENTO_FAILURE_SUPERVISOR_ENABLED.
GRANT SELECT ON ai_runtime_terminal_outcomes TO <usage_role>;
-- Group 1 unit wallet (migrations 000100 + 000110: photo units and video units, one balance per unit_kind; independent of LIVE_CREDIT_ENABLED). The ledger is append-only.
-- Migration 000100 already grants this to every non-owner role that can UPDATE live_credit_lots (the grants follow the tables when 000110 renames them); run it by hand only if
-- the usage role was granted live_credit_lots AFTER the migration ran, or the migration role owns the tables.
GRANT SELECT, INSERT, UPDATE ON unit_wallet_lots, unit_wallet_allocations TO <usage_role>;
GRANT SELECT, INSERT ON unit_wallet_ledger, unit_wallet_fences, clawback_receipts TO <usage_role>;
GRANT USAGE ON SEQUENCE unit_wallet_ledger_id_seq TO <usage_role>;
-- M5 (low / exhausted credit email): settlement queues the notice in its own savepoint. Without these grants the
-- notice is simply not queued (a warning is logged) and settlement is unaffected; grant them to receive the emails.
-- NOT covered by the non-owner Postgres suite: that suite runs these notices as a superuser. A least-privilege
-- login is only verified once these three grants are applied and a real settlement queues a message.
GRANT INSERT ON email_outbox TO <usage_role>;
GRANT SELECT ON tenant_members, users TO <usage_role>;
```

  The 018 Postgres test suite applies precisely the grants up to and including `ai_runtime_terminal_outcomes` to its
  non-superuser role, so a passing run shows those suffice; the three M5 grants above are not part of that proof.
* History is durable: no table cascades from `tenants`; deleting a tenant that has Live Credit history fails until
  the history is archived.
* Rollback: `000049_live_credit_ledger.down.sql` drops the five tables and three functions. Disabled, nothing
  depends on them. With data present, archive first.

## Running the Postgres suite

```
LIVENTO_018_TEST_DATABASE_URL=postgres://<superuser>@127.0.0.1:<port>/livento_018_x    # seed/inspect only
LIVENTO_018_TEST_APP_DATABASE_URL=postgres://<nosuper_nobypassrls>@127.0.0.1:<port>/livento_018_x
cd cmd/usage-service && GOWORK=off go test -p 1 ./...
```

Both URLs must be loopback `livento_018_*` databases with migrations 1..94 applied. Without them the Postgres tests
skip. The suite truncates the Live Credit tables and deletes `source='ai_runtime'` webhook rows, so use a
disposable database only (never a shared one, never port 5432 of a developer machine).

## Operating notes

### Credit packs v1: coordinated cutover (migration 000089)

This cutover must stop writes; do not run old and new ledger writers together.
Migration 000090 must also be applied before starting the new usage binary.
It adds `live_credit_lot_allocation_segments` with forced tenant RLS and an
explicit `segment_tracking` flag on sessions. Grant the usage role SELECT,
INSERT and DELETE on the segment table as shown above. Both up migrations are
idempotent; 000090 down is a documented no-op preserving financial provenance.

For tracked sessions, retained billable time keeps its original lot. Corrections
return only removed segments to the lots that funded them, including expired lots;
the refund keeps the lot's expiry and cannot create unlimited credit. New time
uses FEFO at that time's availability/expiry boundaries. The aggregate allocation
table remains a projection of segment totals. Ledger/lot parity alone cannot
detect wrong-lot refunds: also verify segment provenance and spendable balance.

Existing pre-000090 allocation sessions remain untracked with their balances
unchanged by migration. Preserve their per-lot totals on equal-duration settlement;
on shrink refund earliest-expiring original allocations first and allocate only
growth. Their exact historical ranges are unknown. Pre-rollout nonzero
`legacy_billed_ms` keeps its baseline correction behavior without invented segments.
Do not roll back to a writer that rebuilds every allocation by FEFO after segment
tracking has begun.

1. Pause checkout/admin dispatch. Stop every OLD usage-service, customer-service,
   and platform-admin-service replica, worker, cron job and automatic restart.
   Drain requests and wait for their open database transactions to finish.
   Confirm no old process or scheduled job can write again. Pausing only checkout
   is insufficient: an old usage worker can still grant or settle ledger entries.
2. Apply migrations 000089 and 000090, then the projection table grants above. New packs
   remain inactive; existing topups keep their current sale flags. Up is repeatable;
   down intentionally retains all data and additive schema. Up/down/up is safe.
3. Start the new usage-service, then new customer-service and platform-admin-service.
   Verify the expiry-aware build on every replica before resuming checkout/dispatch.
   New usage transactions lazily capture the final pre-cutover ledger balance and
   meter baselines under the tenant lock. There are no old writes after that snapshot;
   new grants and settlement write ledger/lots atomically in the same transaction.
4. Using the migration/audit role that can read all tenants, run this read-only
   reconciliation. It must return zero rows. Include expired and future lots here:
   this checks accounting parity, not spendable balance. Uncaptured tenants have
   no projection to compare yet. Also compare a sampled customer/admin summary
   against the available, unexpired lots for that tenant.

```sql
WITH ledger AS (
 SELECT tenant_id, sum(CASE direction WHEN 'credit' THEN amount_ms ELSE -amount_ms END) AS net_ms
 FROM live_credit_ledger_entries GROUP BY tenant_id
), lots AS (
 SELECT tenant_id, sum(remaining_ms) AS net_ms FROM live_credit_lots GROUP BY tenant_id
)
SELECT a.tenant_id, coalesce(e.net_ms,0) AS ledger_ms, coalesce(l.net_ms,0) AS lot_ms
FROM live_credit_lot_accounts a LEFT JOIN ledger e USING (tenant_id)
LEFT JOIN lots l USING (tenant_id)
WHERE coalesce(e.net_ms,0) <> coalesce(l.net_ms,0);
```

5. Run `psql <migration-connection> -v ON_ERROR_STOP=1 -f scripts/activate-credit-packs-v1.sql`.
   The script verifies all four validity/minute definitions, enables the four new
   packs, then disables every other topup, atomically. It can be rerun safely.
   Check exactly the four new codes are active and checkout-enabled, and old topups
   are disabled. Resume checkout/admin dispatch. Existing pending orders still
   settle with their frozen unlimited duration; they are not rewritten.
6. Smoke duplicate payment delivery and a live crossing a lot expiry on staging.
   Re-run the parity query after the smoke. Inspect the expiry fields in both summaries.

If parity differs, stop cutover and investigate old writers or failed projection
changes; do not rewrite ledger or automatically grant the difference. This query
is detection only. No ongoing legacy-delta synchronization is needed under the
mandatory stop/drain sequence. Mixed-version writes remain unsupported. Once new
lots exist, rollback is to another expiry-aware build; do not restart old usage.
To close sales during an incident, disable both sale flags for the four new codes;
retain ledger, orders, lots and allocations. A down migration does not erase them.

Admin low-balance share now measures current spendable wallet balance (not a
historical window-end reconstruction). The restricted
`platform_admin_business_credit_lots_v1` view includes captured accounts; accounts
not captured yet retain the unlimited ledger fallback. Historical usage totals
continue to use the append-only ledger.

* A settlement or intake failure loses nothing: intake rows are durable and the meter stays open, so the next pass
  retries. The worker logs `live credit pass failed` / `live credit settlement failed`.
* `conflict` rows are alerts (a Runtime producer bug): the log line carries the webhook event id and tenant.
* Open meters of sessions that never end (a crashed Runtime) are re-settled every pass until P0-FB-020 supplies a
  terminal; the charge stops at the last lease's expiry.
* Not in this slice: the Runtime `budget-lease` route (S6, Runtime PR), the Web block (S7), liveness-bounded
  charging for a lost Runtime (020). The ai-connector lease loop, start gate and FLAG-018-1 (Go side) are the next section.

## ai-connector lease loop, start gate and system end (S5)

Source: `cmd/ai-connector-service/internal/usecase/live_credit_lease.go`. **Default off.** With
`LIVE_CREDIT_ENFORCEMENT` unset no client, loop or gate is built and no network call is made; start, commands and the
observer composition behave exactly as before.

| Variable (ai-connector) | Default | Meaning |
|---|---|---|
| `LIVE_CREDIT_ENFORCEMENT` | `false` | Master switch. On, startup **fails closed** unless a real `AI_RUNTIME_BASE_URL`, `AI_RUNTIME_ADMIN_TOKEN` and `LIVE_CREDIT_INTERNAL_SECRET` (the same value usage-service holds) are set. |
| `USAGE_SERVICE_URL` | `http://usage-service:8008` | Shared with the budget client. |
| `LIVE_CREDIT_SERVICE_TIMEOUT` | `3s` | Per call to usage-service. |
| `LIVE_CREDIT_CLOSING_RESERVE_MS` | `120000` | **Confirmed by Anh 2026-10-03; must equal usage-service's.** Decides which lease is the last normal one (nothing but the reserve left above it). A lower value here only makes closing start a little later; a higher one earlier. |
| `LIVE_CREDIT_RENEW_MARGIN` | `15s` | DR-CONFIG-001 default. Renew, or start closing, this long before the lease the Runtime holds expires. |
| `LIVE_CREDIT_RETRY_INTERVAL` | `5s` | Wait after a failed usage-service or Runtime call. |
| `LIVE_CREDIT_CLOSING_POLL_INTERVAL` | `2s` | While closing, how often phase:ending is checked. |
| `LIVE_CREDIT_PRELIVE_GRACE` / `LIVE_CREDIT_PRELIVE_MAX` | `60s` / `10m` | A session with no claimed start this long after the loop was armed, or a claimed start still not live after the max, releases the loop (no renewals reserve tenant entitlement for a session that never goes live). |
| `LIVE_CREDIT_RECOVER_INTERVAL` / `LIVE_CREDIT_RECOVER_PAGE_SIZE` | `30s` / `200` | Recovery re-scan period (also the cap of the failed-scan backoff, which starts at the retry interval and doubles) and sessions per page. |

Behavior:

* **Start gate.** Right before `RequestAutonomousStart` sends `start` (and only when no start was claimed yet) the gate
  requires the Runtime capability `budget.lease.v1`, takes the first lease (`POST /internal/v1/live-credits/leases`) and
  pushes it (`POST /api/v1/sessions/{id}/execution/budget-lease`, admin token). Denied `entitlement_exhausted` answers
  409 `ENTITLEMENT_EXHAUSTED`: the session stays READY and nothing is charged (a merchant cancel is
  `CANCELED(pre_live_cancel)`). Anything else (usage-service down, missing capability, push failure, another denial)
  answers 503 `LIVE_CREDIT_UNAVAILABLE`: **fail closed**, unlike `BUDGET_FAIL_OPEN`. A first lease that leaves less than the
  renew margin of paid time is also refused (`ENTITLEMENT_EXHAUSTED`: only the closing reserve is left). The push is retried
  once; a lease that still cannot be pushed is abandoned (it lapses unused). The gate runs on every start attempt that has no
  live lease loop for the execution (a restart, a loop that ended), not only the first; with a live loop it is a no-op. The
  loop is armed by the first lease, so renewal continues even if `start` itself fails and is retried.
* **Unused first lease.** usage-service denies `lease_expired` for a lapsed latest lease only when the session has start
  evidence (media evidence or a Runtime first_ai_broadcast): live time may then have passed unleased. A session that never
  went live holds no billable time, so its lapsed lease is superseded by a fresh one (the lapsed row stays as history;
  append-only and the tenant lock are unchanged), and a READY session can always be started once entitlement exists.
* **Billing cutoff = contiguous lease chain.** The lease limit used by settlement and by the enforcement upper bound is the
  end of the identity's contiguous chain of leases (sequence order, stopping at the first lapsed gap, i.e. a lease that
  starts after the previous one's `granted_until`), not the latest `granted_until`. A replacement lease issued after a lapse
  therefore never extends billing over the lapsed gap when start evidence arrives late: the Runtime stopped at the earlier
  expiry. A gap-free chain is unchanged.
* **Renewal.** One loop per execution renews `RENEW_MARGIN` before expiry and pushes each lease. A failed renewal pushes
  nothing and sends nothing: the Runtime lease expires by itself and the Runtime ends the session (S6). A push that fails
  transiently retries the same lease; 409 `stale_generation` / `already_terminal` stop the loop; a lower sequence is
  `applied:false` and harmless; 422 `invalid_expires_at` is logged and a fresh lease is taken.
* **Exhaustion (D5).** When a renewal is denied `entitlement_exhausted` (or the lease in hand is the last normal one) the
  loop sends ONE system `end` through `RequestSystemEnd` (actor `system:live-credits`, `reason_code`
  `entitlement_exhausted`, admin plane, `requested_at` = session creation so a retry is the identical intent) with
  `command_id = "lce:" + hex(SHA-256(L(tenant) L(business) L(runtime) L(generation) L("entitlement_exhausted")))`,
  reused on every retry and across restarts, then requests the **final** lease (stable key, so a retry returns the same
  lease). If `phase:ending` has not arrived when the final lease expires it sends a system `emergency_end`; that id
  additionally appends `L("emergency_end")` because a command_id binds one command. Nothing is charged after that.
* **Closing never precedes live.** The system end is sent only when the Runtime phase is warming/selling/closing (a READY
  session with a claimed start waits; one that never started releases the loop and the next start runs the gate again),
  because the Runtime rejects an early end durably (`invalid_lifecycle_state`). If a stored rejected system command exists
  anyway, the next attempt uses `LiveCreditCommandIDAttempt(identity, command, n)` (attempt 0 is the canonical id; n appends
  `L("attempt") L(n)`); true retries replay the same attempt, so idempotency holds and a restart converges on the first
  unused attempt without a second applied end.
* **Not live, not renewed.** Before each renewal the loop reads the Runtime: terminal or another generation releases it; a
  READY session with no claimed start after `PRELIVE_GRACE` (or a claimed start not live after `PRELIVE_MAX`) releases it; when
  the lease lapses while a claimed start is still not live the loop is released instead of entering closing (nothing to end).
  Concurrent start attempts for one execution take one lease (per-session lock). The system end/emergency_end attempt ids are
  capped at 8 per identity and command (ERROR logged), so a Runtime that keeps rejecting cannot create unbounded rows.
* **Recovery.** A background task scans every active session (keyset pages by id, `LIVE_CREDIT_RECOVER_PAGE_SIZE`) and arms
  the loop for each whose Runtime shows a claimed start and phase preparing/ready/warming/selling (renews) or closing
  (resumes closing). A failed scan (listing or a Runtime read) is retried with backoff until it succeeds, and the scan then
  repeats every `LIVE_CREDIT_RECOVER_INTERVAL`, so a session claimed later is picked up. Lease rows belong to usage-service;
  end commands replay by `command_id`, so recovery never double-ends. A session whose loop ended because usage-service
  denied further leases is re-armed by the next scan and denied again (one cheap call per interval).
* **Ending reason.** An applied system end/emergency_end reports the ending to stream-service with reason
  `entitlement_exhausted` (accepted by `ExecutionEndingReasons`); the durable `ENDED(entitlement_exhausted)` record is
  019's, whose migration 000047 already allows the reason.
* **FLAG-018-1, Go side.** `pkg/executioncontract`: `entitlement_exhausted` is accepted as an `ended` reason; an optional
  `reason_code` rides `CommandRequest` (wire name `reason_code`, only on `end`/`emergency_end`, only for the system
  actor; the outcome echoes it as `end_reason`). Absent `reason_code` changes nothing on the wire. Merchants cannot
  set it: `RequestExecutionCommand` takes no reason, `RequestSystemEnd` is the only producer.

Known limits (documented, not hidden):

* The Runtime commands route authenticates with `viewer_auth` and then checks the admin token inside the handler, so a
  reason-coded command carrying only the admin token passes only if the Runtime also accepts it on the viewer plane.
  Verify against the deployed Runtime before activation (the Runtime PR owns this).
* Clocks: renewal timing uses the ai-connector clock against usage-service `granted_until`; keep both on NTP.

### Activation checklist (per environment; all required)

1. usage-service: `LIVE_CREDIT_ENABLED=true`, `LIVE_CREDIT_INTERNAL_SECRET` set; ledger accounting verified (above).
2. Runtime advertises `usage.evidence.v1` (017), `command.end` / `command.emergency_end` (016) and `budget.lease.v1` (S6,
   `LIVE_CREDIT_LEASE_ENFORCEMENT` on the Runtime).
3. The 010 media-evidence port is frozen and live (until then `start` cannot be established and no session is charged:
   fail-safe to the merchant).
4. FLAG-018-1 recorded in the spec and the Runtime side deployed.
5. Set the closing reserve to the same value in usage-service and ai-connector; confirm the DR-CONFIG-001 numbers with Anh.
6. Set `LIVE_CREDIT_ENFORCEMENT=true` on ai-connector with `AI_RUNTIME_ADMIN_TOKEN` and `LIVE_CREDIT_INTERNAL_SECRET`.
7. Smoke: grant a test entitlement, start a session, watch leases pushed every ~45 s, exhaust it, see one system `end`,
   `phase:ending` and the ending reason `entitlement_exhausted`; with entitlement 0 confirm start is refused 409 and
   nothing is charged.
8. Rollback: unset `LIVE_CREDIT_ENFORCEMENT` and restart ai-connector. Sessions in flight keep their Runtime lease until
   it expires, then the Runtime ends them (S6); turn the Runtime switch off first if that is unwanted.

## Go-live credit gate (stream-service, `LIVE_CREDIT_GOLIVE_GATE_ENABLED`, default off)

Before this gate the credit check happened only at the KOL "start" command in ai-connector, which runs AFTER go-live: a
tenant without credit could still publish a Live to the Page and was refused afterwards. With the gate on,
`stream-service` asks usage-service (`GET /internal/v1/live-credits/tenants/{id}/go-live-check`, internal secret) right
before it publishes. usage-service runs the SAME availability computation as `IssueLease` (balance minus the upper-bound
unsettled accrual of every open session minus running leases, under the tenant lock) and answers `eligible` when at least
the closing reserve (120000 ms) plus the smallest first lease the runtime accepts (15000 ms) is left, so the two gates
cannot drift apart. Not eligible: `409 ENTITLEMENT_EXHAUSTED`; an answer that cannot be read: `503 LIVE_CREDIT_UNAVAILABLE`
(fail closed). A repeated go-live on a session that is already LIVE is idempotent and never asks again.

The first-lease floor is `LIVE_CREDIT_RENEW_MARGIN` (default 15 s), read by BOTH usage-service (go-live check) and
ai-connector (lease loop): keep the two equal. The gate lives in the Facebook P0 go-live path, so stream-service refuses to
start with the flag on and `P0_MEDIA_JOIN_ENABLED` off.

Known limit: the check does not reserve anything. Two Lives of the SAME tenant started at the same instant can both pass
it; the lease issued at start still decides, exactly as before. Needs `LIVE_CREDIT_INTERNAL_SECRET` in the stream-service
environment (same value as usage-service; add it to the Kubernetes secret too); with the flag on and no secret the service
refuses to start. Enable it only after a test Live proves both outcomes.

## Plan catalog v2 and unit wallet rollout (Group 1)

1. Apply migrations 000100 to 000111 (000110 turns the never-released credit schema into the photo/video unit wallet; it refuses if any credit data exists). The ten new packs are seeded with checkout OFF and with their fixed allowances (live minutes, photo units, video units); every legacy plan and top-up is
   switched off at once (their previous state is kept in `plan_catalog_v2_backup`, restored by the 000101 down migration).
2. Deploy usage-service, then customer-service. An old customer-service must not be running when sale opens: it would
   not freeze `photo_units_granted` / `video_units_granted` and the units would be lost. Also deploy the avatar-eligibility consumers
   (ai-host-service, stream-service, ai-connector-service) BEFORE activation: they read `service_plans.eligibility_rank`,
   and an old build compares `sort_order`, which would let the new packs qualify for year-restricted avatars.
3. Verify the wallet: `POST /internal/v1/unit-wallet/grants` (body with `unit_kind` photo or video) for a test tenant (key `admin:verify-...`) and
   `GET /internal/v1/unit-wallet/tenants/{id}/summary` answer 200 (a 500 or permission error means the usage role lacks the grants above).
4. Open sale: `psql -f scripts/activate-plan-catalog-v2.sql` (checks the ten plans, enables checkout for them only; trial stays closed).
5. The activation script verifies each pack against the price sheet (amount, minutes, photo units, video units, validity, period) in one
   transaction; on any drift it raises and enables nothing.
6. Rollback of the sale: `UPDATE service_plans SET checkout_enabled = FALSE` for the ten codes. 000111 down drops the two report views; 000110 down (run as a
   superuser or BYPASSRLS role) turns the unit schema back into the credit schema and refuses while any unit wallet lot, ledger row or
   fence exists, any order froze units, any unit command or unit clawback exists, or a plan outside the catalog grants units.
