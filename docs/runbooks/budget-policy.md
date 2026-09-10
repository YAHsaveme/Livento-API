LIVENTO BUDGET POLICY RUNBOOK
=============================

Scope
-----
This runbook covers monthly AI budget enforcement, downgrade, lock, reservation,
actual-cost reconciliation, incident handling, and rollout.

Decision Model
--------------
1. Base cost = actual cost in the UTC calendar month + active reservations.
2. If policy is disabled, action is allow.
3. If base cost reaches the lock threshold, action is lock.
4. If standard projected cost reaches the downgrade threshold:
   - use downgrade when downgraded projected cost remains below lock;
   - otherwise lock.
5. Allow and downgrade reserve effective estimated cost until actual cost arrives,
   dispatch fails, or reservation TTL expires.

Required Configuration
----------------------
- BUDGET_POLICY_ENABLED=true
- BUDGET_INTERNAL_SECRET=<same random secret in both services>
- USAGE_SERVICE_URL=http://usage-service:8008
- BUDGET_SERVICE_TIMEOUT=3s
- BUDGET_FAIL_OPEN=false in production
- BUDGET_ESTIMATE_*_MICROS calibrated against provider invoices

Deployment Order
----------------
1. Back up PostgreSQL and verify migration history.
2. Apply migration 000016_budget_policy.up.sql.
3. Verify every existing tenant has one budget_policies row.
4. Configure BUDGET_INTERNAL_SECRET in the secret manager.
5. Deploy usage-service and verify /readyz.
6. Deploy ai-connector-service with BUDGET_FAIL_OPEN=false.
7. Deploy NGINX and frontend.
8. Submit one low-cost request and verify allow plus an active reservation.
9. Publish a usage event with cost_usd and verify the reservation becomes committed.
10. Exercise downgrade and lock in a non-production tenant.

Operational Queries
-------------------
Set tenant context before reading RLS-protected tables:

  BEGIN;
  SELECT set_config('app.current_tenant', '<tenant-uuid>', true);

Current policy:

  SELECT * FROM budget_policies WHERE tenant_id = '<tenant-uuid>';

Current month actual cost:

  SELECT COALESCE(SUM(amount_usd), 0)
  FROM budget_cost_events
  WHERE tenant_id = '<tenant-uuid>'
    AND occurred_at >= date_trunc('month', CURRENT_TIMESTAMP)
    AND occurred_at < date_trunc('month', CURRENT_TIMESTAMP) + interval '1 month';

Active reservations:

  SELECT request_id, workload_type, reserved_cost_usd, expires_at
  FROM budget_reservations
  WHERE tenant_id = '<tenant-uuid>' AND status = 'active'
  ORDER BY expires_at;

Recent decisions:

  SELECT request_id, action, reason, projected_cost_usd, policy_version, created_at
  FROM budget_decisions
  WHERE tenant_id = '<tenant-uuid>'
  ORDER BY created_at DESC
  LIMIT 100;

  ROLLBACK;

Incident: Unexpected Lock
-------------------------
1. Read the public budget summary and note actual, reserved, and policy version.
2. Check for a burst of active reservations and their expiry times.
3. Confirm actual provider cost events are not duplicated. The unique usage-event
   constraint should prevent this; do not delete audit rows manually.
4. Compare the decision request fingerprint and workload estimate.
5. If estimates are too high, adjust rate configuration through deployment
   configuration and redeploy AI connector.
6. Policy changes must use the current version through the public API.

Incident: Budget Service Unavailable
------------------------------------
1. Check usage-service /healthz and /readyz.
2. Check PostgreSQL connectivity, migration 000016, and connection pool saturation.
3. Verify BUDGET_INTERNAL_SECRET matches in both services.
4. Verify service DNS and NetworkPolicy allow AI connector to reach port 8008.
5. Keep BUDGET_FAIL_OPEN=false in production. Do not bypass financial enforcement
   unless an authorized incident commander accepts and records the exposure.

Incident: Reservation Does Not Clear
------------------------------------
1. Verify the actual usage event contains request_id and cost_usd.
2. Confirm request_id equals the generation job ID or live-chat request ID.
3. Check Kafka lag for the usage billing consumer.
4. Verify reservation expires_at. Expiration is applied on the next evaluation or
   summary read and removes the amount from active totals.
5. For a confirmed failed runtime request, call the internal release endpoint with
   a documented reason; the operation is idempotent.

Monitoring
----------
Alert on:
- budget lock decisions by tenant and workload;
- downgrade rate changes;
- Budget Service 5xx, timeout, and authentication failures;
- active reservations past expires_at;
- estimate-to-actual variance by workload and provider;
- usage consumer lag and cost events without request_id;
- policy update conflicts and unauthorized attempts.

Rollback
--------
Application rollback is safe while migration 000016 remains installed. Disable new
enforcement only through an approved BUDGET_POLICY_ENABLED change. Drop migration
000016 only when no deployed binary reads or writes budget tables and after exporting
decision and cost audit records.
