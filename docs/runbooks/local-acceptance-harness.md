# Local cross-service acceptance harness (P0-FB-022, LOCAL-ONLY)

Repeatable local evidence that the merged P0-FB code behaves correctly **across** services: the real
API binaries (`stream-service`, `ai-connector-service`, `usage-service`) and the real Runtime application
(lifespan, Postgres stores, execution contract, usage evidence, terminal outcomes, failure detection) run
together against a disposable PostgreSQL. Every external boundary is a controlled double.

**What this is not.** It is not Facebook, LemonSlice, LiveKit, LLM or TTS evidence, it is not a production
or SLA claim, and it does not replace task 023 (the real development-asset journey). Every artifact it
writes carries the label `LOCAL-ONLY: controlled doubles; not Facebook, LemonSlice, LiveKit, LLM or TTS evidence`.
Nothing is deployed, no Meta/OBS action is taken, nothing is spent, no provider key is read (child
processes get a whitelisted environment, never the caller's).

## Prerequisites

| Need | Notes |
|---|---|
| Go (version in `go.mod`) | builds the three API binaries; offline works with a warm module cache |
| PostgreSQL 16 server binaries (`initdb`, `pg_ctl`, `createdb`, `postgres`) | on `PATH`; a private cluster is created under `.acceptance-cache/pgdata-<port>` |
| `migrate` (golang-migrate) | on `PATH` or `MIGRATE=/path/to/migrate`; applies `migrations/` |
| Python 3.11+ with `asyncpg`, `fastapi`, `uvicorn`, `pydantic` | simplest: the Runtime's own venv (`uv sync --frozen` in `services/product/backend_service`). Set `PY` to its interpreter |
| Runtime checkout | `LIVENTO_RUNTIME_ROOT` (default `../ai-livestream-commerce-vn`); only `git archive` of `services/product` is used, the checkout is never modified |

Ports: PostgreSQL `55470` (override `ACC_PG_PORT`), services `55471`-`55474`. The harness refuses `5432`
and refuses to start if its port is taken. It only ever stops processes it started, after checking their
command line, and never uses a name-based kill.

## Run

```bash
cd deployments/acceptance
$PY run.py prepare                 # build API binaries, extract Runtime source at LIVENTO_RUNTIME_REF (default origin/main)
$PY run.py list                    # scenarios, what each covers, and what is NOT run
$PY run.py run                     # all scenarios (about 4-6 minutes)
$PY run.py run s01_startup_no_comment s06_end_normal_and_emergency
$PY run.py mutation-check          # proves the assertions FAIL when behaviour is wrong (see below)
```

`run` exits non-zero if any assertion fails, if a scenario crashes, or if a generated secret appears in any
retained file. `s09_runtime_kill` kills the Runtime and must run last (the default order does).

## Scenarios (what is asserted)

| Scenario | Proves locally |
|---|---|
| `s01_startup_no_comment` | approved autonomous opening and the full multi-product program run with **zero viewer input**; every voiced turn passed approved-speech validation; only approved script text reached TTS |
| `s02_grounded_comment` | after the opening, a burst of price questions goes through the Runtime canonical ingress, safety gate, reducer and Director to one answer; the **answer turn's own chunks** (not the whole session) must carry the price claim of the answered product and no other claim |
| `s03_unsafe_duplicate_ungrounded` | profanity and prompt injection rejected at intake; oversize 413; missing `moderation_ref` 422; cross-tenant scope rejected; duplicate event id not routed twice; direct `say` disabled; **ungrounded model output is rejected and never voiced** |
| `s04_controls` | Hold/Resume/Interrupt through the real API facade: truthful rejection before start, applied outcomes, replay idempotency, changed-content conflict, another tenant's JWT refused, forged cross-tenant End refused |
| `s05_zero_entitlement` | zero entitlement lease is denied (`entitlement_exhausted`) and writes nothing; funded lease granted; replay returns the same lease without a debit |
| `s06_end_normal_and_emergency` | End and Emergency End via the merchant API path: applied, business `ending`, then durable `ENDED` record (`merchant_command`), business `ended`, one record per session, no spoken closing (recorded P0 gap) |
| `s07_provider_fault` | an injected TTS fault stops the session and the API records `FAILED`; the failed turn is never reported finished |
| `s08_two_tenants_products` | two tenants (1 and 3 products) side by side, each with its own marker, product ids, facts, claims and script texts: each tenant voices its own marker and never the other's, no cross-tenant comment/command, separate grants, ending A leaves B live with no record |
| `s09_runtime_kill` | Runtime process killed mid-session: API supervisor records `FAILED/runtime_lost` once per tenant, business `failed`, record stable |

### Not run (declared, not faked)

`run.py list` prints these and every `summary.json` and `manifest.json` repeats them:
Kafka-driven start flow (sessions are SQL-seeded), platform-connector/Facebook comment intake, API
moderation-service (only the Runtime's own safety gate screens comments), media join/egress (first-broadcast
and media-teardown evidence are harness literals), usage debits and lease-expiry stop (need media join), Web
browser, load beyond two tenants, API crash windows and hot-store recovery (covered by the earlier local X
evidence, reports 78-80), spoken closing (recorded product gap), unknown-product / unknown-fact question
semantics, LLM fault, avatar/render fault, media and platform faults, network partition and latency, dependency
(Postgres/Redis/Kafka) outage, Runtime kills at phases other than live, and real provider semantics (023).

### Controlled doubles (all LOCAL-ONLY)

Runtime render backend `mock`; LLM and TTS doubles (the LLM emits an allowed claim for the asked product, or an
ungrounded one on demand; TTS produces no audio and can be delayed or made to fail); explicit hash embedder
for the Director; in-memory approved-script source; harness-literal media-readiness / first-broadcast /
teardown evidence; `moderation_ref` label on comments. The double is `runtime_double.py`; it imports the
Runtime's own unit-test helpers read-only.

## Evidence

Default folder `.acceptance-runs/<utc>/` (git-ignored; set `ACC_EVIDENCE_DIR`). To retain a run, copy the
whole folder into the spec repository evidence area together with the report that cites it.

| File | Contents |
|---|---|
| `manifest.json` | API sha/branch/dirty count, Runtime sha, binary sha256, tool versions, ports, non-secret flags, doubles, not-run list, mutation |
| `scenarios/<name>.json` | label, every assertion with pass/fail and detail, stage latencies, per-session correlated rows: stream session, status events, runtime mapping, terminal record, ledger, leases, compact Runtime event trace, TTS texts, suppressed close-loop counts |
| `summary.json` | per-scenario verdict, failed checks, `secret_scan`, not-run list |
| `SHA256SUMS` | hash of every retained file |
| `logs/` | stdout/stderr of the three API services and the Runtime, PostgreSQL log |
| `mutation-check.json` | written by `mutation-check` |

Secrets are generated per run (`secrets.token_hex`) and never printed; `summary.json.secret_scan` fails the
run if any generated value appears in any retained file.

## Mutation check: the harness must fail when behaviour is wrong

`mutation-check` first runs each involved scenario **unmutated** (baseline must pass, in the same run), then reruns it
with one wrong behaviour injected. A mutation counts as detected only if the scenario fails, with **no harness error**
(a crash or timeout is not a detection), and a **named assertion** for that behaviour is among the failures.

| Mutation | Wrong behaviour injected | Scenario | Assertion that must fail |
|---|---|---|---|
| `skip_kill` | the fault is never injected, yet FAILED is expected | `s09_runtime_kill` | business session FAILED after Runtime loss |
| `claim_success` | after the fault the business session is forced to `ended` | `s09_runtime_kill` | business session FAILED after Runtime loss |
| `supervisor_off` | the API failure supervisor is disabled | `s09_runtime_kill` | durable FAILED/runtime_lost record |
| `convergence_off` | business convergence is disabled | `s06_end_normal_and_emergency` | business session converged to ended |
| `tenant_leak` | the TTS double voices the other tenant's text | `s08_two_tenants_products` | voiced its own content and never the other's marker |
| `wrong_answer` | the LLM double answers every question with the delivery claim | `s02_grounded_comment` | answer turn voiced the price claim |

`tenant_leak` and `wrong_answer` inject the wrong behaviour into the doubles, so they prove the assertions can see
leakage and wrong answers; they are not claims about the Runtime.

## Postgres ownership

Each harness process takes a non-blocking OS-level exclusive lock (`msvcrt.locking` on Windows, `fcntl.flock` on POSIX) on a
per-port lock file **before anything else** and keeps it for its whole lifetime. The OS drops it when the process dies, so
there is no stale state, no takeover and no lock-file deletion. If the lock cannot be taken, or the port is busy, the harness
refuses and touches nothing. It also writes a unique token file into the data directory; teardown stops and deletes a cluster
only while holding the lock and only if token, postmaster pid and command line (our data directory, our port) all match.
All setup runs inside the cleanup scope.

`run.py selftest-ownership` proves: (0) a busy port is refused and nothing is created; (1) two live harnesses: the second is
refused and the first stays intact; (2) harness A (a separate process) is killed, its lock vanishes with it and B acquires
(and B is refused while A is alive); (3) a forced failure after `pg_up` leaves no Postgres or data directory; (4) the killed-harness helper itself has try/finally cleanup, and a forced migrate failure inside it leaves no Postgres.

## Known limits and observations

- Developed and run on Windows 11 (PowerShell/Git Bash, Go 1.26, PostgreSQL 16.4, Python 3.12 from the Runtime venv). The
  process handling has a `/proc` path for Linux but it has **not** been run there. Linux/CI use is untested.
- The harness is not wired into CI; running it needs a Runtime venv and PostgreSQL server binaries that the CI jobs do not provision.

- Timing values (supervisor grace, probe timeouts, tick intervals) are shortened test configuration, not
  production settings or an SLA.
- The Director re-issues a rejected `close` decision in a tight loop once all sales stages are done (no
  approved closing exists at P0). The double keeps the first three and counts the rest
  (`suppressed_close_loop` in evidence) so the loop is visible and bounded.
- Comments that carry a threat or a phone number pass the Runtime's own gate (`safe_input`); API moderation is
  not in this loop, so the gate's coverage is not asserted beyond the cases above.
- The API database user is the cluster superuser, so this is not row-level-security evidence; privilege proof
  stays with the API real-Postgres owner/app tests.
