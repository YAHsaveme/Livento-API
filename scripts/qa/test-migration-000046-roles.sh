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
role_of() { q -d postgres -c "select 'p0_media_scanner_' || left(encode(sha256(convert_to('$1','UTF8')),'hex'),16)"; }
checks() { # <db>: the per-database scanner role owns the function, PUBLIC has no EXECUTE, no setting-gated policy
  local owner acl pol
  owner=$(q -d "$1" -c "select proowner::regrole from pg_proc where proname='p0_media_work_v1'")
  [[ "$owner" == "$(role_of "$1")" ]] || { echo "FAIL owner=$owner"; return 1; }
  acl=$(q -d "$1" -c "select proacl from pg_proc where proname='p0_media_work_v1'")
  [[ "$acl" != *"{="* && "$acl" != *",="* ]] || { echo "FAIL PUBLIC EXECUTE: $acl"; return 1; }
  pol=$(q -d "$1" -c "select count(*) from pg_policy where polname='stream_sessions_p0_media_scan'")
  [[ "$pol" == 0 ]] || { echo "FAIL old policy present"; return 1; }
  # the egress ledger: FORCEd RLS with a tenant policy, scoped definer function owned by the scanner role
  [[ "$(q -d "$1" -c "select relrowsecurity and relforcerowsecurity from pg_class where relname='session_egress_ledger'")" == t ]] || { echo "FAIL ledger RLS not forced"; return 1; }
  [[ "$(q -d "$1" -c "select count(*) from pg_policy where polrelid='session_egress_ledger'::regclass and polname='session_egress_ledger_tenant_isolation'")" == 1 ]] || { echo "FAIL ledger tenant policy"; return 1; }
  [[ "$(q -d "$1" -c "select proowner::regrole from pg_proc where proname='p0_egress_due_v1'")" == "$owner" ]] || { echo "FAIL due function owner"; return 1; }
  acl=$(q -d "$1" -c "select proacl from pg_proc where proname='p0_egress_due_v1'")
  [[ "$acl" != *"{="* && "$acl" != *",="* ]] || { echo "FAIL PUBLIC EXECUTE on due function: $acl"; return 1; }
}
cleanup() {
  local d r
  for d in r46_a r46_b r46_c r46-col-a r46_col_a "$LONGDB"; do
    [[ -n "$d" ]] || continue
    r=$(role_of "$d" 2>/dev/null || true)
    q -d postgres -c "drop database if exists \"$d\" with (force)" >/dev/null 2>&1 || true
    [[ -z "$r" ]] || q -d postgres -c "drop role if exists $r" >/dev/null 2>&1 || true
  done
  for r in r46_m1 r46_m2 r46_su; do q -d postgres -c "drop role if exists $r" >/dev/null 2>&1 || true; done
}
LONGDB=r46_$(printf 'x%.0s' $(seq 1 59))   # 63 characters
trap cleanup EXIT
cleanup
q -d postgres -c "create role r46_su login superuser" -c "create role r46_m1 login createrole" -c "create role r46_m2 login createrole"
q -d postgres -c "create database r46_a owner r46_su" -c "create database r46_b owner r46_m1" -c "create database r46_c owner r46_m2"

all_up r46_su r46_a && cycle r46_su r46_a && checks r46_a && echo "A superuser migrator: OK"
all_up r46_m1 r46_b && cycle r46_m1 r46_b && checks r46_b && echo "B creating CREATEROLE migrator: OK"
all_up r46_m2 r46_c && cycle r46_m2 r46_c && checks r46_c && echo "C second database, different CREATEROLE migrator (role from B exists): OK"

# D: a stale scanner role for database r46_c created by another role that m2 has no ADMIN on.
STALE=$(role_of r46_c)
q -d postgres -c "drop database r46_c with (force)" -c "drop role if exists $STALE" -c "create role $STALE nologin" -c "create database r46_c owner r46_m2"
if out=$(all_up r46_m2 r46_c 2>&1); then echo "FAIL D: migration succeeded without ADMIN OPTION"; exit 1; fi
grep -q "GRANT $STALE TO r46_m2 WITH ADMIN OPTION" <<<"$out" || { echo "FAIL D: error is not actionable: $out"; exit 1; }
q -d postgres -c "grant $STALE to r46_m2 with admin option"
# the failed run left 000046's tables behind (psql -f is not one transaction); down cleans them
cycle r46_m2 r46_c && checks r46_c && echo "D pre-existing role: actionable failure, then OK after the documented pre-step"

# E (final-heads review): names that used to collide after sanitizing/truncating (r46-col-a vs r46_col_a),
# and a 63-character name, each migrated by a different CREATEROLE role.
q -d postgres -c "create database \"r46-col-a\" owner r46_m1" -c "create database r46_col_a owner r46_m2" -c "create database \"$LONGDB\" owner r46_m1"
all_up r46_m1 r46-col-a && checks r46-col-a
all_up r46_m2 r46_col_a && checks r46_col_a
all_up r46_m1 "$LONGDB" && checks "$LONGDB"
[[ "$(role_of r46-col-a)" != "$(role_of r46_col_a)" ]] || { echo "FAIL: colliding role names"; exit 1; }
[[ ${#LONGDB} -eq 63 && $(role_of "$LONGDB" | wc -c) -le 64 ]] || { echo "FAIL: long name"; exit 1; }
echo "E collision probe (r46-col-a vs r46_col_a, 63-character database): OK"
