# RESUME 021 API (written when the session was cut over to a new session, 2026-10-05)

Worktree D:\LiventoWorkspace\wt-021api, branch p0-fb/021-api-merchant-outcomes (from origin/main 23dd0c9; no drift found yet because code anchors were not re-audited).
Also pushed to wip/021-api-checkpoint.

## Done
- Read brief, C-TERMINAL/C-RESCUE contracts (spec origin/main 3afdf5b).
- DTO doc docs/contracts/merchant-outcomes-v1.md and 15 fixtures testdata/merchant_outcomes_v1/ (generated; terminal ENDED/FAILED/CANCELED, not_recorded, unavailable, unsupported, stale_generation, disabled, unavailable error, live-credits disabled, command pending/not_recorded/unavailable/applied/rejected).
## In progress
- Nothing in code. Fixtures are UNREVIEWED against real handlers; note LIVE_CREDITS_DISABLED code name is a proposal, check usage-service handler cmd/usage-service/internal/delivery/http/live_credit_handler.go.
## Not started
- Anchor re-audit (git show origin/main:<path> for brief anchors), tests-first, A1 handler/usecase, A2 repository lookup (new read-only command audit reader), A3 disabled code and stage availability audit, D1 flag+capability, gateway.conf/nginx.conf/pkg/contract/production_release_contract_test.go routes (copy the live-credits summary route pattern), real-Postgres tests on port 55450 (none started; no Postgres running), mutation checks, gofmt/mod tidy/vet/test -p 1/verify scripts/gitleaks, draft PR, CI worktree wt-ci021api (not created; template origin/ci/p0-fb-020-api-self-hosted-exact-verification).
## Next commands
- cd D:\LiventoWorkspace\wt-021api; git fetch; git show origin/main:cmd/ai-connector-service/internal/delivery/http/ai_runtime_execution_handler.go
- Network note: git fetch to spec repo failed once with connection reset; retry works.
## Tests: none written. Deviations: none yet (a few DTO choices: command_ref hidden, 404 for foreign session). CI: nothing created.
