#!/usr/bin/env bash
# Preflight for the Livento BE server bundle. Read-only: starts nothing, contacts nothing.
# Reports WHICH variables are missing / still placeholders / too short. It never prints values.
#   usage: scripts/preflight.sh [path/to/.env]      (default: ./.env next to docker-compose.yml)
set -Eeuo pipefail

dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
envfile="${1:-${dir}/.env}"
compose="${dir}/docker-compose.yml"
fail=0
warn=0

bad()  { printf 'FAIL  %s\n' "$*"; fail=$((fail + 1)); }
note() { printf 'WARN  %s\n' "$*"; warn=$((warn + 1)); }
ok()   { printf 'ok    %s\n' "$*"; }

[ -f "${envfile}" ] || { echo "FAIL  ${envfile} not found (cp .env.example .env)"; exit 1; }

# --- .env permissions (only meaningful on Linux) ---
if perm="$(stat -c '%a' "${envfile}" 2>/dev/null)"; then
  case "${perm}" in
    600|400) ok ".env permission ${perm}" ;;
    *) bad ".env permission is ${perm}; run: chmod 600 ${envfile}" ;;
  esac
fi

# --- parse KEY=VALUE without sourcing (no code execution, no echo of values) ---
declare -A env_map=()
while IFS= read -r line || [ -n "${line}" ]; do
  case "${line}" in ''|'#'*) continue ;; esac
  key="${line%%=*}"
  [[ "${key}" =~ ^[A-Za-z_][A-Za-z0-9_]*$ ]] || continue
  val="${line#*=}"
  # strip one layer of matching quotes
  if [[ "${val}" =~ ^\"(.*)\"$ ]] || [[ "${val}" =~ ^\'(.*)\'$ ]]; then val="${BASH_REMATCH[1]}"; fi
  env_map["${key}"]="${val}"
done < "${envfile}"

get() { printf '%s' "${env_map[$1]-}"; }

is_placeholder() {
  # empty, CHANGE_ME*, example.com / example hosts, .invalid
  local v="$1"
  [ -z "${v}" ] && return 0
  case "${v}" in
    *CHANGE_ME*|*example.com*|*.example|*.example:*|*.invalid*|*REPLACE_ME*) return 0 ;;
  esac
  return 1
}

# --- 1. every variable the compose file marks as required (${VAR:?...}) ---
mapfile -t required < <(grep -oE '\$\{[A-Z0-9_]+:\?' "${compose}" | sed -E 's/^\$\{//; s/:\?$//' | sort -u)
missing=(); placeholder=()
for k in "${required[@]}"; do
  v="$(get "${k}")"
  if [ -z "${v}" ]; then missing+=("${k}")
  elif is_placeholder "${v}"; then placeholder+=("${k}"); fi
done
if [ "${#missing[@]}" -gt 0 ]; then bad "unset/empty (${#missing[@]}): ${missing[*]}"; else ok "all ${#required[@]} required variables are set"; fi
if [ "${#placeholder[@]}" -gt 0 ]; then bad "still a placeholder (${#placeholder[@]}): ${placeholder[*]}"; fi

# --- 2. secrets must be long enough (>= 32 chars) ---
short=()
for k in JWT_SECRET CSRF_KEY METRICS_BEARER_TOKEN AUDIT_LOG_HMAC_SECRET STUDIO_LAYOUT_SIGNING_SECRET \
         PLATFORM_CONNECTOR_INTERNAL_SECRET STREAM_SERVICE_WEBHOOK_SECRET BUDGET_INTERNAL_SECRET \
         REALTIME_INTERNAL_SECRET PLATFORM_TOKEN_ENCRYPTION_KEY PLATFORM_OAUTH_STATE_SECRET \
         AI_RUNTIME_MEDIA_SECRET AI_WEBHOOK_SECRET AI_RUNTIME_OPERATOR_SECRET REDIS_PASSWORD; do
  v="$(get "${k}")"
  if [ -n "${v}" ] && ! is_placeholder "${v}" && [ "${#v}" -lt 32 ]; then short+=("${k}"); fi
done
if [ "${#short[@]}" -gt 0 ]; then bad "shorter than 32 chars: ${short[*]}"; else ok "secret lengths"; fi

# --- 3. the same value must not be reused across distinct secrets ---
declare -A seen=(); dup=()
for k in JWT_SECRET CSRF_KEY METRICS_BEARER_TOKEN AUDIT_LOG_HMAC_SECRET STUDIO_LAYOUT_SIGNING_SECRET \
         PLATFORM_CONNECTOR_INTERNAL_SECRET STREAM_SERVICE_WEBHOOK_SECRET BUDGET_INTERNAL_SECRET \
         REALTIME_INTERNAL_SECRET PLATFORM_TOKEN_ENCRYPTION_KEY PLATFORM_OAUTH_STATE_SECRET \
         AI_RUNTIME_MEDIA_SECRET AI_WEBHOOK_SECRET REDIS_PASSWORD; do
  v="$(get "${k}")"; is_placeholder "${v}" && continue
  if [ -n "${seen[${v}]-}" ]; then dup+=("${k}=${seen[${v}]}"); else seen["${v}"]="${k}"; fi
done
if [ "${#dup[@]}" -gt 0 ]; then note "same value reused (names only): ${dup[*]}"; fi

# --- 4. database DSN sanity (no value printed) ---
app_env="$(get APP_ENV)"; dsn="$(get DATABASE_URL)"
case "${dsn}" in postgres://*|postgresql://*) ;; *) bad "DATABASE_URL is not a postgres:// URL" ;; esac
if [ "${app_env}" = "production" ]; then
  case "${dsn}" in *sslmode=verify-full*) ok "DATABASE_URL uses sslmode=verify-full" ;;
    *) bad "APP_ENV=production requires DATABASE_URL with sslmode=verify-full" ;; esac
fi
case "${dsn}" in *@localhost*|*@127.0.0.1*|*@postgres:*) note "DATABASE_URL points at this host; the DB should be the external DB server" ;; esac
case "${dsn}" in *://postgres:*|*://livento_migrator:*) note "DATABASE_URL looks like a superuser/owner role; use the non-owner app role (db/roles.sql.example)" ;; esac

# --- 5. P0 flags: report state only (ON/off), never other values ---
flag_state() { case "$(get "$1")" in true|TRUE|1) echo ON ;; *) echo off ;; esac; }
printf 'info  P0 flags: LIVENTO_P0_RESCUE_COMMANDS=%s P0_MEDIA_JOIN_ENABLED=%s FACEBOOK_COMMENT_COLLECTOR_ENABLED=%s FACEBOOK_LIVE_RTMP_ENABLED=%s AI_RUNTIME_CONFIGURED=%s\n' \
  "$(flag_state LIVENTO_P0_RESCUE_COMMANDS)" "$(flag_state P0_MEDIA_JOIN_ENABLED)" \
  "$(flag_state FACEBOOK_COMMENT_COLLECTOR_ENABLED)" "$(flag_state FACEBOOK_LIVE_RTMP_ENABLED)" "$(flag_state AI_RUNTIME_CONFIGURED)"
if [ "$(flag_state LIVENTO_P0_RESCUE_COMMANDS)" = ON ] && [ -z "$(get AI_RUNTIME_ADMIN_TOKEN)" ]; then
  bad "LIVENTO_P0_RESCUE_COMMANDS is on but AI_RUNTIME_ADMIN_TOKEN is empty (ai-connector will refuse to start)"
fi
if [ "$(flag_state FACEBOOK_COMMENT_COLLECTOR_ENABLED)" = ON ] && [ "$(get FACEBOOK_COMMENT_ACCESS_MODE)" = development_test ] \
   && [ -z "$(get FACEBOOK_COMMENT_DEVELOPMENT_TEST_ALLOWLIST)" ]; then
  bad "development_test comment collector needs a non-empty FACEBOOK_COMMENT_DEVELOPMENT_TEST_ALLOWLIST (inert entry is fine at first)"
fi
if [ "$(flag_state P0_MEDIA_JOIN_ENABLED)" = ON ]; then
  note "P0_MEDIA_JOIN_ENABLED is on: requires API PR #22 (API main a0f0580+) in the checked-out LIVENTO_API_REF, migration 000046, PostgreSQL 16 (README, section P0 flags)"
fi

# --- 5b. pinned release refs (printed; compared with the local checkouts when git is available) ---
api_ref="$(get LIVENTO_API_REF)"; web_ref="$(get LIVENTO_WEB_REF)"
for pair in "LIVENTO_API_REF:${api_ref}:${dir}/../.." "LIVENTO_WEB_REF:${web_ref}:$(get WEB_REPO_DIR)"; do
  name="${pair%%:*}"; rest="${pair#*:}"; ref="${rest%%:*}"; repo="${rest#*:}"
  if is_placeholder "${ref}"; then bad "${name} not set (record the git tag/SHA being deployed)"; continue; fi
  case "${repo}" in /*|[A-Za-z]:*) ;; *) repo="${dir}/${repo}" ;; esac
  if head="$(git -C "${repo}" rev-parse HEAD 2>/dev/null)" && want="$(git -C "${repo}" rev-parse "${ref}^{commit}" 2>/dev/null)"; then
    if [ "${head}" = "${want}" ]; then ok "${name}=${ref} (${head:0:12}) matches checkout"
    else bad "${name}=${ref} but checkout is at ${head:0:12}; checkout the pinned ref, then rebuild"; fi
  else
    note "${name}=${ref}: cannot compare with checkout at ${repo}"
  fi
done

# --- 5c. APP_ENV must equal the allowlist "environment" (inert placeholder entries ignored) ---
for k in FACEBOOK_COMMENT_DEVELOPMENT_TEST_ALLOWLIST FACEBOOK_LIVE_DEVELOPMENT_TEST_ALLOWLIST; do
  while IFS= read -r e; do
    [ "${e}" = inert ] && continue
    [ "${e}" = "${app_env}" ] || note "${k} environment differs from APP_ENV; change both together (README, first-run)"
  done < <(printf '%s' "$(get "${k}")" | grep -oE '"environment" *: *"[^"]*"' | sed -E 's/.*: *"([^"]*)"/\1/')
done

# --- 5d. DB CA ---
if [ -s "${dir}/secrets/db-ca.pem" ] && [ -z "$(get DATABASE_TLS_CA_PEM)" ]; then
  note "secrets/db-ca.pem exists but DATABASE_TLS_CA_PEM is empty; run scripts/render-db-ca-env.sh"
fi

# --- 6. migrate job secret files (only needed when running the migrate profile) ---
for f in secrets/migrate_database_url secrets/db-ca.pem; do
  [ -f "${dir}/${f}" ] && ok "${f} present" || note "${f} missing (needed only for: docker compose --profile migrate run --rm migrate ...; create an empty db-ca.pem if no private CA)"
done
if [ -s "${dir}/secrets/migrate_database_url" ] && [ -n "${dsn}" ] && [ "$(tr -d '\r\n' < "${dir}/secrets/migrate_database_url")" = "${dsn}" ]; then
  bad "secrets/migrate_database_url equals DATABASE_URL: the migrator (owner) DSN must be a different role"
fi

# --- 7. compose must parse with this env file ---
if command -v docker >/dev/null 2>&1; then
  if docker compose --env-file "${envfile}" -f "${compose}" config -q 2>/dev/null; then ok "docker compose config -q"
  else bad "docker compose config -q failed (run it by hand to see which variable is wrong)"; fi
else
  note "docker not installed here; skipped docker compose config -q"
fi

printf '\n%d failure(s), %d warning(s)\n' "${fail}" "${warn}"
[ "${fail}" -eq 0 ]
