#!/usr/bin/env bash
# M7.5 load test driver. Run ON the load machine (S4), from the directory that holds this file, ./bin, ./migrations.
#   LT_LEVELS="1 5 10 25 50 100" LT_DUR=40s ./run.sh [read|lifecycle|all]
# NEVER points at production: the stack is a private docker network (project "ltest"), fake secrets, fake data, no published ports.
# Not in the stack: Kafka, Redis, Runtime, LLM/TTS/avatar, LiveKit, Facebook, PayOS, ClickHouse, ai-connector, platform-admin.
set -euo pipefail
cd "$(dirname "$0")"
K6_IMAGE=${K6_IMAGE:-grafana/k6:0.54.0}
LEVELS=${LT_LEVELS:-"1 5 10 25 50"}
DUR=${LT_DUR:-40s}
WHAT=${1:-all}
OUT=${LT_OUT:-./results}
export LT_TENANTS=${LT_TENANTS:-50} LT_SESSIONS=${LT_SESSIONS:-100} LT_PRODUCTS=${LT_PRODUCTS:-50}
mkdir -p "$OUT"; chmod +x bin/*; chmod 777 "$OUT"
DC="docker compose -f compose.yaml"

# ---- 1. refuse to run on a busy machine --------------------------------------------------------------
busy() { echo "BUSY: $*  -> not running"; exit 3; }
[ -z "$(docker ps -q)" ] || busy "containers already running: $(docker ps --format '{{.Names}}' | tr '\n' ' ')"
pgrep -f 'Runner.Worker' >/dev/null && busy "a CI job (Runner.Worker) is running"
awk -v l="$(cut -d' ' -f1 /proc/loadavg)" 'BEGIN{exit !(l>1.5)}' && busy "load average $(cut -d' ' -f1 /proc/loadavg)"
[ "$(awk '/MemAvailable/{print int($2/1024)}' /proc/meminfo)" -ge 3500 ] || busy "less than 3.5 GB RAM available"
[ "$(df -m / | awk 'NR==2{print $4}')" -ge 6000 ] || busy "less than 6 GB disk free"
HAD_IMAGES=$(docker images --format '{{.Repository}}:{{.Tag}}')
echo "$HAD_IMAGES" > "$OUT/images_before.txt"

cleanup() {
  set +e
  [ -n "${SAMPLER:-}" ] && kill "$SAMPLER" 2>/dev/null
  $DC down -v --remove-orphans --timeout 5 >/dev/null 2>&1
  for img in "$K6_IMAGE" alpine:3.20; do grep -qx "$img" "$OUT/images_before.txt" || docker rmi "$img" >/dev/null 2>&1; done
  echo "cleanup done"
}
trap cleanup EXIT

# ---- 2. stack ----------------------------------------------------------------------------------------
$DC up -d pg
for i in $(seq 1 60); do $DC ps pg --format '{{.Health}}' | grep -q healthy && break; sleep 2; done
docker run --rm --network ltest_ltnet --name ltest-setup -e LT_TENANTS -e LT_SESSIONS -e LT_PRODUCTS \
  -v "$PWD/../../migrations:/migrations:ro" -v "$PWD/seed.sql:/seed.sql:ro" -v "$PWD/setup-db.sh:/setup-db.sh:ro" \
  postgres:16 sh /setup-db.sh
$DC up -d stream aihost usage
for i in $(seq 1 60); do
  ok=1
  for h in stream:8004 aihost:8003 usage:8008; do
    docker run --rm --network ltest_ltnet --name ltest-probe alpine:3.20 wget -q -T 2 -O /dev/null "http://$h/healthz" 2>&1 || ok=0
  done
  [ $ok = 1 ] && break; sleep 2
done
[ $ok = 1 ] || { $DC logs --tail 15 stream 2>&1 | cut -c1-300; echo "stack did not become healthy"; exit 4; }
echo "stack healthy"; [ -z "${LT_HOLD:-}" ] || { echo "holding ${LT_HOLD}s (debug)"; sleep "$LT_HOLD"; }

# ---- 3. sampler: container CPU/mem + postgres connections every 2 s ----------------------------------
( while true; do
    echo "T $(date +%s) load=$(cut -d' ' -f1-3 /proc/loadavg) memavail_mb=$(awk '/MemAvailable/{print int($2/1024)}' /proc/meminfo)"
    docker stats --no-stream --format '{{.Name}} cpu={{.CPUPerc}} mem={{.MemUsage}}' | grep ltest
    docker exec ltest-pg-1 psql -U postgres -d livento -Atc "select 'pg_conns total='||count(*)||' active='||count(*) filter (where state='active')||' waiting='||count(*) filter (where wait_event_type is not null and state='active') from pg_stat_activity where datname='livento'" 2>/dev/null
    sleep 2
  done >> "$OUT/sampler.log" ) &
SAMPLER=$!

# ---- 4. k6 runs --------------------------------------------------------------------------------------
runk6() { # script level
  local s=$1 v=$2
  echo "== $s vus=$v dur=$DUR"
  echo "MARK $(date +%s) $s $v" >> "$OUT/sampler.log"
  docker run --rm --network ltest_ltnet --name ltest-k6 --memory 1500m -e LT_VUS="$v" -e LT_DUR="$DUR" -e LT_TENANTS \
    -v "$PWD/k6:/k6:ro" -v "$PWD/$OUT:/out" "$K6_IMAGE" run --quiet --summary-export="/out/${s}_${v}.json" "/k6/${s}.js" \
    > "$OUT/${s}_${v}.log" 2>&1 || echo "k6 exit non-zero (thresholds/errors) for $s $v"
  tail -n 3 "$OUT/${s}_${v}.log"
  sleep 5
}
for v in $LEVELS; do [ "$WHAT" = lifecycle ] || runk6 read "$v"; done
for v in $LEVELS; do [ "$WHAT" = read ] || runk6 lifecycle "$v"; done
$DC logs --tail 50 stream aihost usage > "$OUT/service_logs_tail.txt" 2>&1 || true
docker exec ltest-pg-1 psql -U postgres -d livento -Atc "select count(*) from stream_sessions" > "$OUT/final_session_count.txt" || true
echo "finished"
