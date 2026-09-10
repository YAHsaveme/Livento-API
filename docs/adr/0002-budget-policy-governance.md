# ADR 0002: Budget Policy Downgrade and Lock

- Status: Accepted
- Date: 2026-07-11
- Owners: AI Platform, FinOps, Backend

## Context

LIVENTO submits text, audio, image, frame, and video workloads to an external AI Runtime. Multiple requests can arrive concurrently for one tenant. Checking a monthly total without reserving projected cost allows concurrent requests to pass against the same remaining budget.

## Decision

`usage-service` owns budget policy, decisions, reservations, and actual monetary cost. `ai-connector-service` estimates the next workload and requests one of three actions before calling AI Runtime:

- `allow`: run the requested output configuration.
- `downgrade`: remove video, images, and frames while preserving configured text or audio outputs.
- `lock`: do not call AI Runtime.

Money is represented as integer micro-USD in Go and `NUMERIC(18,6)` in PostgreSQL. Thresholds are integer basis points. Public JSON amounts are decimal strings.

Evaluation runs in one PostgreSQL transaction. The tenant policy row is locked with `SELECT ... FOR UPDATE`; expired reservations are closed; actual cost and active reservations are summed; then the decision and optional reservation are inserted. `(tenant_id, request_id)` and a SHA-256 request fingerprint make retries idempotent and detect conflicting reuse.

Actual provider cost remains authoritative. A usage event carrying `cost_usd` creates one append-only cost event and commits the matching reservation. Failed dispatches release their reservation; abandoned reservations expire by TTL.

Production uses fail-closed behavior when Budget Service cannot be reached. Development may explicitly enable fail-open. Internal endpoints require `X-Livento-Internal-Secret`.

## Consequences

- Concurrent submissions cannot reserve the same remaining budget.
- Downgrade can preserve low-cost live interaction before a hard lock.
- Estimates must be calibrated against provider invoices and monitored for variance.
- A Budget Service outage blocks new production AI cost, while active streams and already submitted jobs continue.
- Policy decisions and actual cost events are immutable audit records; reservations are mutable lifecycle records.

## Rejected Alternatives

- In-memory counters: not durable and inconsistent across replicas.
- Redis-only limits: useful for throughput but insufficient as the financial source of truth.
- Floating-point money: introduces rounding drift at thresholds.
- Checking after AI submission: cannot prevent cost already incurred.
