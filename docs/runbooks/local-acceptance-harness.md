# Local cross-service acceptance harness (P0-FB-022 and 022-B, LOCAL-ONLY)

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
| Livento-Web checkout (optional, for `s18`) | `ACC_STUDIO_DIR` (or `LIVENTO_WEB_ROOT`, default `../Livento-Web`) pointing at `apps/studio` with `npm ci --prefix apps/studio` done (Node 22, Playwright Chromium). Without it `s18` is not registered and `run.py list` reports `web_browser_journey_not_run` |
| Go test binary for `s17` | the same Go toolchain; `go test -tags acceptance` runs `cmd/moderation-service/internal/usecase/acceptance_gate_test.go` (excluded from every normal build/test by the tag) |

Ports: PostgreSQL `55470` (override `ACC_PG_PORT`), services `55471`-`55474`, API->Runtime latency forwarder `+5`, browser gateway `+6`, Studio dev server `+7`
(with `ACC_PG_PORT=55500` that is `55500`-`55507`; two harnesses at once need different `ACC_PG_PORT` and `ACC_CACHE`). The harness refuses `5432`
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
$PY run.py mutation-check lease_no_expiry web_applied_lie   # only the named mutations (and the baselines they need)
```

`run` exits non-zero if any assertion fails, if a scenario crashes, or if a generated secret appears in any
retained file. `s09_runtime_kill` kills the Runtime and must run last (the default order does). `s14`, `s18` also kill or restart the
Runtime (or the ai-connector) and bring back only the process the harness itself started.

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
| `s10_lease_expiry_stop` | 022-6: a lease that expires without renewal stops the Runtime (`FAILED/control_lost`, business `failed`, one record); a renewed lease keeps the session live. See "022-6 finding" below |
| `s11_unknown_input` | 022-4: two ISOLATED cases (unknown product `ZETA-9000`, then unknown fact colour/material) with a model that INVENTS facts. Each must produce an answer decision correlated by provenance event ids to THOSE comments, that reached the model and was REJECTED by approved-speech validation (content_rejected for the same turn, never spoken). Nothing unsupported is voiced, the session stays live |
| `s12_llm_avatar_fault` | 022-5: an LLM fault and an avatar/render fault each end the session as one durable `FAILED/runtime_error`, never a success |
| `s14_runtime_kill_phases` | 022-5: one Runtime kill issued only after the harness verified an unfinished program turn AND an unfinished Q&A answer turn (TTS in progress) plus a ready-never-started session and an End in progress. All four sessions (prepare, speech, Q&A, closing) must end as exactly one durable `FAILED/runtime_lost` record, never `ended`; a timeout fails; restarts the Runtime |
| `s15_network_latency` | 022-5: 0.2 s RTT between API and Runtime is tolerated (hold/resume/interrupt applied, session live); 1.2 s RTT (above the 300 ms probe timeout) ends `FAILED/runtime_lost` and the Runtime is fenced, so no split brain |
| `s16_postgres_outage` | 022-5: Postgres stopped for about 6 s: the merchant command is not reported applied while it is down, the session is neither ended nor failed afterwards, a command applies, and the full End path converges |
| `s17_api_moderation` | 022-2: the real moderation gate (real rule engine, real Postgres queue repository, Kafka publisher replaced by an in-process capture) approves normal comments, blocks threats and OTP phishing, escalates a phone number; only approved comments are handed to the Runtime; none of the blocked texts reaches TTS. Plain URLs are NOT blocked by the phrase rules (recorded as an observation, not asserted) |
| `s18_web_merchant_journey` | 021-1 / 022-3: real Studio (Web main, `VITE_P0_MERCHANT_OUTCOMES_ENABLED=true`) in Chromium against the real API facade and Runtime: truthful live state (internal first broadcast, no terminal not shown as ended, viewers unknown not 0); hold/resume applied; a command whose response is lost is recovered by lookup (one command id, applied once); a command that never arrives is not shown as applied; in-app session switch and workspace switch show only their own hold state; durable ENDED (B, A2) and FAILED (A1, Runtime killed) after reload with the Runtime gone; API outage state and recovery; Live Credit block after a grant. Writes screenshots and a gateway report (real vs stubbed paths) |

### Not run (declared, not faked)

`run.py list` prints these and every `summary.json` and `manifest.json` repeats them with the precise reason. Highlights:
- **Kafka start flow and Kafka outage**: no broker exists locally (nothing listening, no Kafka/Redpanda binary, Docker Desktop engine stopped, no cached
  image) and `pkg/eventbus` is kafka-go only (no in-memory transport). Not run and not faked. `s17` therefore exercises the moderation gate use case
  without the topic; the binary's Kafka wiring and the ai-connector chat consumer are not run.
- **Redis outage**: no Redis exists in this stack. **Packet loss and partition**: only latency is injected.
- platform-connector/Facebook comment intake, media join/egress, usage debits, lease expiry with real media, load beyond two tenants, API crash windows and
  hot-store recovery (earlier local X evidence, reports 78-80), spoken closing (recorded product gap), real model behaviour on unknown input, real
  providers (023).
- **Web scope limits** (`web_scope_limits`): one Chromium, one viewport, Vite dev server, stubbed shell reads, no real login, no a11y/visual regression.
- **Recorded limitation** (`web_new_tab_during_outage_and_switch_back`): the Studio keeps the merchant-outcomes binding only for the session on screen. After
  leaving an ended/failed session and returning once the Runtime forgot it, the durable terminal is not shown and the hero falls back to the pre-021 viewer
  count (`0 nguoi xem`). `s18` records it as an `OBSERVATION` and asserts only that nothing of another session leaks.

### Controlled doubles (all LOCAL-ONLY)

Runtime render backend `mock` (can be made to fail); LLM and TTS doubles (the LLM emits an allowed claim for the asked product, an
ungrounded one, or an invented one on demand, or fails; TTS produces no audio and can be delayed or made to fail); explicit hash embedder
for the Director; in-memory approved-script source; harness-literal media-readiness / first-broadcast /
teardown evidence; `moderation_ref` label on comments (in `s17` the real gate's queue item id). The double is `runtime_double.py`; it imports the
Runtime's own unit-test helpers read-only. `stack.py` adds an in-process TCP forwarder in front of the Runtime for the API's calls (latency), and
`webgw.py` is the browser gateway (see below).

### Browser gateway (`webgw.py`, `s18`)

The Studio talks to one API base URL. The gateway forwards `/workspaces/{t}/ai-runtime/**` to ai-connector, `/streams/**` to stream-service and
`/live-credits/**`, `/budget/**` to usage-service (all REAL, and the real Runtime behind ai-connector) and answers the remaining shell reads from
harness seed data. Every stubbed path is counted and written to the scenario evidence (`gateway.STUBBED_by_gateway_not_real`). Merchant outcomes,
command outcomes, execution state and the live credit summary are never stubbed. The gateway can drop a command request or its response (to model
a lost network answer) and, only under the named mutations, lie about a command lookup or hide the outcomes read.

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
| `lease_no_expiry` | the probe lease is 10 minutes instead of 2 s | `s10_lease_expiry_stop` | Runtime stopped after lease expiry |
| `renewal_ignored` | the renewal is never sent | `s10_lease_expiry_stop` | renewed lease kept the session live |
| `unknown_leak` | after the opening the TTS double voices a sentence about the unknown product | `s11_unknown_input` | unknown product was never voiced |
| `unknown_comments_dropped` | the unknown-input comments are never sent (the Director has nothing to select) | `s11_unknown_input` | answer decision correlated to THESE comments |
| `invention_not_rejected` | the model does not invent, so the answer is grounded and spoken | `s11_unknown_input` | REJECTED that answer |
| `fault_skipped` | LLM/avatar fault never injected, FAILED expected | `s12_llm_avatar_fault` | business session became FAILED |
| `latency_ignored` | severe latency never applied | `s15_network_latency` | severe latency ... FAILED |
| `outage_skipped` | Postgres never stopped | `s16_postgres_outage` | Postgres was actually down |
| `claim_success_phases` | after the kill the speech session is forced to `ended` | `s14_runtime_kill_phases` | Runtime loss ended as a durable FAILED/runtime_lost record |
| `supervisor_off_phases` | the API failure supervisor is disabled, so even the never-started session gets no record | `s14_runtime_kill_phases` | prepare: Runtime loss ended as a durable FAILED/runtime_lost record |
| `moderation_allow_all` | the moderation rule engine is replaced by allow-everything | `s17_api_moderation` | gate decision for ... |
| `web_applied_lie` | the gateway answers the lookup of a never-delivered command as applied | `s18_web_merchant_journey` | the UI does not claim a new 'applied' |
| `web_outcomes_outage` | the gateway answers the outcomes read as unavailable | `s18_web_merchant_journey` | the durable terminal is still shown (failed, runtime lost) |

`tenant_leak` and `wrong_answer` inject the wrong behaviour into the doubles, so they prove the assertions can see
leakage and wrong answers; they are not claims about the Runtime.

## 022-6 finding: the lease-expiry "did not stop within 10 s" probe was a SETUP issue

The harness starts the Runtime directly, and the API lease recovery loop (`LIVE_CREDIT_RECOVER_INTERVAL`) then claims the active session, pushes its own lease
(sequence 1, about 60 s) and keeps renewing it. A probe lease with a sequence at or below the API's is an idempotent replay (`applied: false`) and is ignored,
and the renewing API lease keeps the session alive, so nothing stops within 10 s. Pushing a HIGHER sequence with a 2 s expiry stops the Runtime about 1 s
after expiry (poll 1 s) and the API records `FAILED/execution_failed/control_lost` about 1 s later. Not a product bug. `s10` encodes the correct probe.

## Observations that are not fixed here

- With the Runtime at `origin/main`, a rejected `answer_*` decision is re-decided on every tick and each retry invokes the LLM (`s11` evidence: `llm_calls_total`,
  per-case `llm_calls`; 86-88 re-decisions in 14 s in the earlier probe). Same class as the rejected-`close` loop; the per-cluster back-off for both is in
  Runtime draft PR justHman/ai-livestream-commerce-vn#80. Run the harness with `LIVENTO_RUNTIME_REF=p0-fb/022b-director-close-backoff` to see it.
- The moderation phrase rules block `OTP` phishing and threats and escalate phone numbers, but a plain URL is approved (`s17` observation).
- The Studio resends an unanswered command with the same id a bounded number of times and Chromium may retry a reset connection; the Runtime applies it once
  (idempotent). `s18` asserts one command id and one applied effect.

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
- The Director re-issued a rejected `close` decision in a tight loop once all sales stages were done (no approved closing exists at P0); fixed by a bounded
  back-off in Runtime draft PR justHman/ai-livestream-commerce-vn#80. The harness uses Runtime `origin/main` (without that fix) by default, and its double keeps
  the first three and counts the rest (`suppressed_close_loop` in evidence).
- Comments that carry a threat or a phone number pass the Runtime's own gate (`safe_input`); `s17` shows the API moderation gate is what blocks or escalates them.
- The API database user is the cluster superuser, so this is not row-level-security evidence; privilege proof
  stays with the API real-Postgres owner/app tests.
