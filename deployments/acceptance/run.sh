#!/usr/bin/env bash
# P0-FB-022 LOCAL-ONLY cross-service acceptance stack. Never deploy; no Meta calls.
#
#   run.sh all [scenario...]   up -> manifest -> scenarios -> evidence -> down (default: smoke)
#   run.sh up | down           manage the disposable stack by hand (down removes volumes)
#   run.sh test [scenario...]  manifest + scenarios + evidence against a running stack
#   run.sh list                implemented scenarios and TODO hooks per task
#
# The Python Runtime runs as a HOST process (small uv venv, mock render, no torch); first run
# extracts the Runtime commit and syncs the venv under ACC_HOME (needs `uv`, see below).
# Env: LIVENTO_RUNTIME_ROOT / LIVENTO_WEB_ROOT (sibling checkouts by default),
# LIVENTO_RUNTIME_REF (default: HEAD of LIVENTO_RUNTIME_ROOT), ACC_HOME (default ~/.cache/livento-acceptance),
# ACC_EVIDENCE_DIR (default .acceptance-runs/<utc>; SHAs are in manifest.json), ACC_KEEP=1 keeps the stack.
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
root="$(cd "$here/../.." && pwd)"
export LIVENTO_API_ROOT="$root"
export LIVENTO_RUNTIME_ROOT="${LIVENTO_RUNTIME_ROOT:-$(cd "$root/../ai-livestream-commerce-vn" && pwd)}"
export LIVENTO_WEB_ROOT="${LIVENTO_WEB_ROOT:-$root/../Livento-Web}"
set -a
# shellcheck source=local-only.env
. "$here/local-only.env"
set +a
# Host address containers use to reach the host-process Runtime (docker bridge gateway).
export ACC_HOST_GATEWAY="${ACC_HOST_GATEWAY:-$(docker network inspect bridge -f '{{(index .IPAM.Config 0).Gateway}}')}"
export ACC_COMPOSE="docker compose --profile app -p ${ACC_PROJECT:-livento-acceptance} --project-directory $root -f $root/docker-compose.yaml -f $here/compose.yaml --env-file $here/local-only.env"
services=(stream-service ai-connector-service)

# Lifecycle topics are pre-created before the app services start: a consumer group that
# joins before its topic exists misses the first prepare event (same warm-up rule as the
# FIND-1 broker suite).
topics=(stream.session.created stream.session.scheduled stream.session.prepare_requested stream.session.ready
  stream.session.started stream.session.stop_requested stream.session.ended stream.session.canceled
  stream.session.failed livestream.chat.message.approved)

ACC_HOME="${ACC_HOME:-$HOME/.cache/livento-acceptance}"
UV="${UV:-$(command -v uv || echo "$ACC_HOME/bin/uv")}"
if [ ! -x "$UV" ]; then  # standalone uv binary (~20 MB); WSL images often lack pip/venv
  mkdir -p "$ACC_HOME/bin"
  curl -fsSL https://github.com/astral-sh/uv/releases/latest/download/uv-x86_64-unknown-linux-gnu.tar.gz     | tar -xz -C "$ACC_HOME/bin" --strip-components=1
  UV="$ACC_HOME/bin/uv"
fi
runtime_src="$ACC_HOME/runtime-src/services/product"
runtime_pid="$ACC_HOME/runtime.pid"

runtime_up() {
  local ref="${LIVENTO_RUNTIME_REF:-$(git -C "$LIVENTO_RUNTIME_ROOT" rev-parse HEAD)}"
  mkdir -p "$ACC_HOME/runtime-src"
  if [ ! -f "$ACC_HOME/runtime-src/.ref" ] || [ "$(cat "$ACC_HOME/runtime-src/.ref")" != "$ref" ]; then
    rm -rf "$ACC_HOME/runtime-src"; mkdir -p "$ACC_HOME/runtime-src"
    git -C "$LIVENTO_RUNTIME_ROOT" archive "$ref" services/product | tar -x -C "$ACC_HOME/runtime-src"
    echo "$ref" > "$ACC_HOME/runtime-src/.ref"
  fi
  # Base deps only: the `director` extra (sentence-transformers/torch) is deliberately not installed.
  (cd "$runtime_src/backend_service" && UV_PYTHON_INSTALL_DIR="$ACC_HOME/py" UV_CACHE_DIR="$ACC_HOME/uvcache"     UV_PROJECT_ENVIRONMENT="$ACC_HOME/runtime-venv" "$UV" sync --frozen --python 3.11 -q)
  runtime_down
  # `;` not `&&`: the `&` below must background python itself so $! is its pid (killable by runtime_down).
  (cd "$runtime_src/backend_service";     PYTHONPATH=src:../llm_service/src:../tts_service/src:../avatar_service/src     APP_ENV=dev RENDER_BACKEND=mock LLM_ENGINE=none TTS_ENGINE=tone SESSION_STORE=memory LIVEKIT_PUBLISH=false     BACKEND_API_TOKEN="$AI_RUNTIME_VIEWER_TOKEN" ADMIN_API_TOKEN="$AI_RUNTIME_ADMIN_TOKEN"     nohup "$ACC_HOME/runtime-venv/bin/python" -m uvicorn backend.main:app --host 0.0.0.0 --port "${ACC_RUNTIME_PORT:-28800}"     > "$ACC_HOME/runtime.log" 2>&1 & echo $! > "$runtime_pid")
  for _ in $(seq 1 60); do
    curl -fs "http://127.0.0.1:${ACC_RUNTIME_PORT:-28800}/api/v1/health/live" >/dev/null && return 0
    sleep 1
  done
  tail -30 "$ACC_HOME/runtime.log"; return 1
}
runtime_down() { [ -f "$runtime_pid" ] && kill "$(cat "$runtime_pid")" 2>/dev/null || true; rm -f "$runtime_pid"; }

up() {
  runtime_up
  $ACC_COMPOSE up -d --wait --wait-timeout 300 kafka postgres redis
  for topic in "${topics[@]}"; do
    $ACC_COMPOSE exec -T kafka kafka-topics.sh --bootstrap-server localhost:9094       --create --if-not-exists --topic "$topic" --partitions 3 --replication-factor 1 >/dev/null
  done
  $ACC_COMPOSE up -d --build --wait --wait-timeout 300 "${services[@]}"
}
down() { runtime_down; $ACC_COMPOSE down -v --remove-orphans; }

test_run() {
  export ACC_EVIDENCE_DIR="${ACC_EVIDENCE_DIR:-$root/.acceptance-runs/$(date -u +%Y%m%dT%H%M%SZ)}"
  mkdir -p "$ACC_EVIDENCE_DIR/logs"
  python3 "$here/acceptance.py" manifest
  status=0
  python3 "$here/acceptance.py" run "${@:-smoke}" || status=$?
  $ACC_COMPOSE ps --format json > "$ACC_EVIDENCE_DIR/logs/compose-ps.jsonl"
  $ACC_COMPOSE logs --no-color --timestamps > "$ACC_EVIDENCE_DIR/logs/compose.log" 2>&1
  $ACC_COMPOSE exec -T kafka kafka-consumer-groups.sh --bootstrap-server localhost:9094 --describe --all-groups \
    > "$ACC_EVIDENCE_DIR/logs/kafka-consumer-groups.txt" 2>&1 || true
  cp "$ACC_HOME/runtime.log" "$ACC_EVIDENCE_DIR/logs/runtime-host.log" 2>/dev/null || true
  echo "evidence: $ACC_EVIDENCE_DIR (LOCAL-ONLY)"
  return "$status"
}

cmd="${1:-all}"
shift || true
case "$cmd" in
  up) up ;;
  down) down ;;
  test) test_run "$@" ;;
  list) python3 "$here/acceptance.py" list ;;
  all)
    [ "${ACC_KEEP:-0}" = 1 ] || trap down EXIT
    up
    test_run "$@"
    ;;
  *) sed -n '2,11p' "$0"; exit 2 ;;
esac
