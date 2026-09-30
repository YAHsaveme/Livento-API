#!/usr/bin/env bash
# P0-FB-022 LOCAL-ONLY cross-service acceptance stack. Never deploy; no Meta calls.
#
#   run.sh all [scenario...]   up -> manifest -> scenarios -> evidence -> down (default: smoke)
#   run.sh up | down           manage the disposable stack by hand (down removes volumes)
#   run.sh test [scenario...]  manifest + scenarios + evidence against a running stack
#   run.sh list                implemented scenarios and TODO hooks per task
#
# Env: LIVENTO_RUNTIME_ROOT / LIVENTO_WEB_ROOT (sibling checkouts by default),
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
export ACC_COMPOSE="docker compose --profile app -p ${ACC_PROJECT:-livento-acceptance} --project-directory $root -f $root/docker-compose.yaml -f $here/compose.yaml --env-file $here/local-only.env"
services=(stream-service ai-connector-service runtime)

# Lifecycle topics are pre-created before the app services start: a consumer group that
# joins before its topic exists misses the first prepare event (same warm-up rule as the
# FIND-1 broker suite).
topics=(stream.session.created stream.session.scheduled stream.session.prepare_requested stream.session.ready
  stream.session.started stream.session.stop_requested stream.session.ended stream.session.canceled
  stream.session.failed livestream.chat.message.approved)

up() {
  $ACC_COMPOSE up -d --wait --wait-timeout 300 kafka postgres redis
  for topic in "${topics[@]}"; do
    $ACC_COMPOSE exec -T kafka kafka-topics.sh --bootstrap-server localhost:9094       --create --if-not-exists --topic "$topic" --partitions 3 --replication-factor 1 >/dev/null
  done
  $ACC_COMPOSE up -d --build --wait --wait-timeout 300 "${services[@]}"
}
down() { $ACC_COMPOSE down -v --remove-orphans; }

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
