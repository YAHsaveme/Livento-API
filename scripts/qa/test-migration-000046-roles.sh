#!/usr/bin/env bash
# Migration 000046 must succeed for every kind of migrator (round 4 R1) and keep isolation:
#   A superuser | B CREATEROLE non-superuser that creates the scanner role | C a different CREATEROLE
#   non-superuser migrating a second database of the same cluster | D role pre-created by someone
#   else: actionable failure, then success after the documented pre-step.
# Usage (disposable cluster only): PGHOST=127.0.0.1 PGPORT=5432 PGUSER=<superuser> scripts/qa/test-migration-000046-roles.sh
set -euo pipefail
export PGCLIENTENCODING=UTF8
M="$(cd "$(dirname "$0")/../../migrations" && pwd)"
q() { psql -qAtX -v ON_ERROR_STOP=1 "$@"; }
mig() { # <user> <db> <file>
  psql -qX -v ON_ERROR_STOP=1 -U "$1" -d "$2" -f "$3" >/dev/null
}
all_up() { for f in $(ls "$M"/*.up.sql | sort); do mig "$1" "$2" "$f" || { echo "FAIL $f as $1"; return 1; }; done; }
cycle() { # down/up/down/up of 000046
  for s in down up down up; do mig "$1" "$2" "$M/000046_p0_media_join.$s.sql" || { echo "FAIL 000046 $s as $1 in $2"; return 1; }; done
}
checks() { # <db>: scanner role owns the function, PUBLIC has no EXECUTE, no setting-gated policy
  local owner acl pol
  owner=$(q -d "$1" -c "select proowner::regrole from pg_proc where proname='p0_media_work_v1'")
  [[ "$owner" == p0_media_scanner_* ]] || { echo "FAIL owner=$owner"; return 1; }
  acl=$(q -d "$1" -c "select proacl from pg_proc where proname='p0_media_work_v1'")
  [[ "$acl" != *"{="* && "$acl" != *",="* ]] || { echo "FAIL PUBLIC EXECUTE: $acl"; return 1; }
  pol=$(q -d "$1" -c "select count(*) from pg_policy where polname='stream_sessions_p0_media_scan'")
  [[ "$pol" == 0 ]] || { echo "FAIL old policy present"; return 1; }
}
cleanup() {
  for d in r46_a r46_b r46_c; do q -d postgres -c "drop database if exists $d with (force)" >/dev/null 2>&1 || true; done
  for r in r46_m1 r46_m2 r46_su; do q -d postgres -c "drop role if exists $r" >/dev/null 2>&1 || true; done
  q -d postgres -Atc "select rolname from pg_roles where rolname like 'p0_media_scanner_r46_%'" | while read -r r; do q -d postgres -c "drop role $r" >/dev/null 2>&1 || true; done
}
trap cleanup EXIT
cleanup
q -d postgres -c "create role r46_su login superuser" -c "create role r46_m1 login createrole" -c "create role r46_m2 login createrole"
q -d postgres -c "create database r46_a owner r46_su" -c "create database r46_b owner r46_m1" -c "create database r46_c owner r46_m2"

all_up r46_su r46_a && cycle r46_su r46_a && checks r46_a && echo "A superuser migrator: OK"
all_up r46_m1 r46_b && cycle r46_m1 r46_b && checks r46_b && echo "B creating CREATEROLE migrator: OK"
all_up r46_m2 r46_c && cycle r46_m2 r46_c && checks r46_c && echo "C second database, different CREATEROLE migrator (role from B exists): OK"

# D: a stale scanner role for database r46_c created by another role that m2 has no ADMIN on.
q -d postgres -c "drop database r46_c with (force)" -c "drop role if exists p0_media_scanner_r46_c" -c "create role p0_media_scanner_r46_c nologin" -c "create database r46_c owner r46_m2"
if out=$(all_up r46_m2 r46_c 2>&1); then echo "FAIL D: migration succeeded without ADMIN OPTION"; exit 1; fi
grep -q "GRANT p0_media_scanner_r46_c TO r46_m2 WITH ADMIN OPTION" <<<"$out" || { echo "FAIL D: error is not actionable: $out"; exit 1; }
q -d postgres -c "grant p0_media_scanner_r46_c to r46_m2 with admin option"
# the failed run left 000046's tables behind (psql -f is not one transaction); down cleans them
cycle r46_m2 r46_c && checks r46_c && echo "D pre-existing role: actionable failure, then OK after the documented pre-step"
