# Local cross-service acceptance harness (P0-FB-022, LOCAL-ONLY)

Build-ahead scaffolding for checklist section B. It is **not** Facebook, media or
production evidence: the Runtime runs with local doubles (`RENDER_BACKEND=mock`,
`LLM_ENGINE=none`, `TTS_ENGINE=tone`) and LiveKit, egress, Web and Meta are
absent. Every evidence file carries that label.

## Run

From WSL or a Linux host with Docker Compose v2.24+, Python 3 and sibling checkouts
`../ai-livestream-commerce-vn` and `../Livento-Web`. Override their locations with
`LIVENTO_RUNTIME_ROOT` and `LIVENTO_WEB_ROOT`:

```bash
deployments/acceptance/run.sh all                 # up, smoke, evidence, teardown
deployments/acceptance/run.sh all smoke two-tenant burst
ACC_KEEP=1 deployments/acceptance/run.sh all      # keep the stack; later: run.sh down
deployments/acceptance/run.sh list                # implemented scenarios + TODO hooks
```

## What it is

- `deployments/acceptance/compose.yaml` layers on top of the root `docker-compose.yaml`
  and keeps the service wiring in one place. It uses its own project name, drops fixed
  container names, publishes ports only on loopback (25432, 28004, 28006, 28800), adds
  a one-shot `migrate` job and the Runtime `backend_service`, built from the Runtime
  checkout's own Dockerfile.
- The stack runs real PostgreSQL, Kafka, Redis, stream-service, ai-connector-service
  and the Python Runtime. Values in `local-only.env` are loopback test values only.
- `acceptance.py` uses only the standard library. It seeds tenants with SQL, as the
  FIND-1 and P0-FB-012 suites do, and mints HS256 access tokens in the same way. It
  drives the stream-service Owner API, polls PostgreSQL and the Runtime execution API,
  and writes the evidence.

Evidence goes to `.acceptance-runs/<utc>-<api-sha>/`, which git ignores:

| File | Contents |
|---|---|
| `manifest.json` | API/Runtime/Web SHA, branch and dirty-file count; migration version; redacted config; Runtime `/health/ready` capabilities; list of doubles |
| `scenarios/<name>.json` | per-session checks and client-side stage timestamps (`create_sent`, `created`, `start_accepted`, `runtime_bound_observed`) |
| `correlation.json` | session, server stage timestamps (`stream_session_status_events`), content, event, command, media, ledger and terminal rows for the run's sessions/tenants, plus Runtime execution state |
| `summary.json` | pass/fail per scenario and the pending hooks |
| `logs/` | compose logs, `ps`, Kafka consumer-group offsets |

## Scenarios

| Scenario | Checks |
|---|---|
| `smoke` | create a session (201) → start (202, `preparing`) → exactly one active `ai_runtime_sessions` row → Runtime execution identity matches the tenant/session. The session stays `preparing` because READY needs merchant binding (FIND-1). |
| `two-tenant` | the smoke checks, plus tenant B cannot read tenant A's session through either workspace |
| `burst` | `ACC_BURST` (default 5) concurrent smoke sessions, each with exactly one Runtime |

## TODO hooks per dependent task

Each hook becomes a `SCENARIOS` entry in `acceptance.py` that reuses
`session_to_preparing()` and `collect()` once the task merges. Running a hook name
exits with code 3 and prints the hook description.

| Task | Hook | To add |
|---|---|---|
| 010 | `media-egress` | real media join; first audio/video and egress IDs in `media` |
| 011 | `facebook-comment-intake` | canonical comment fixture through platform-connector; source ID/time preserved |
| 012 | `guided-session-creation` | replace the SQL seed with Page-bound merchant creation; cross-tenant and expired-connection negatives |
| 013 | `truthful-delivery` | before/during attach, full queue, duplicate retry outcomes |
| 014 | `grounded-qa` | multi-product approved catalog, one reducer decision, comment burst |
| 015 | `moderation-bypass` | raw/direct/say/manual routes rejected; automated allow/block/ambiguous (VAL-MOD-001) |
| 016 | `rescue-commands` | Hold/Resume/Interrupt/End/Emergency; command IDs/outcomes in `command` |
| 017 | `usage-evidence` | signed evidence, duplicate/replayed intervals |
| 018 | `credits-entitlement` | zero-entitlement stop, no double charge; `ledger` rows (VAL-BILLING-001) |
| 019 | `terminal-reconcile` | duplicate/stale/reordered stop reports; `terminal` rows |
| 020 | `fault-injection` | `docker kill`/`pause` of runtime, kafka or postgres mid-session → FAILED, cleanup, credit stop (VAL-RECOVERY-001) |
| 021 | `merchant-outcomes` | Livento-Web `apps/studio` browser assertions against this stack |

The cross-repo integration manifest is `manifest.json`. Run the harness on the exact
integrated SHAs and keep that folder with the evidence report.
