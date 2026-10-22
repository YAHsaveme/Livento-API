#!/bin/sh
# Runs INSIDE a postgres:16 container on the ltest network: create role, apply all *.up.sql in order, seed.
set -eu
export PGPASSWORD=ltpw
P="psql -h pg -U postgres -d livento -v ON_ERROR_STOP=1 -q"
$P -c "CREATE ROLE app LOGIN PASSWORD 'apppw' NOSUPERUSER"
for f in $(ls /migrations/*.up.sql | sort); do $P -f "$f" >/dev/null || { echo "MIGRATION FAILED: $f"; exit 1; }; done
$P -v tenants="${LT_TENANTS:-50}" -v sessions="${LT_SESSIONS:-100}" -v products="${LT_PRODUCTS:-50}" -f /seed.sql
$P -c "GRANT app TO postgres" 2>/dev/null || true
echo "db ready"
