#!/usr/bin/env bash
# Writes DATABASE_TLS_CA_PEM (single line, newlines as \n) into .env from secrets/db-ca.pem.
# Idempotent; never prints the certificate. usage: scripts/render-db-ca-env.sh [.env]
set -Eeuo pipefail
dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
envfile="${1:-${dir}/.env}"
pem="${dir}/secrets/db-ca.pem"
[ -f "${envfile}" ] || { echo "FAIL  ${envfile} not found" >&2; exit 1; }
[ -s "${pem}" ] || { echo "FAIL  ${pem} missing or empty" >&2; exit 1; }
grep -q 'BEGIN CERTIFICATE' "${pem}" || { echo "FAIL  ${pem} contains no PEM certificate" >&2; exit 1; }

value="$(tr -d '\r' < "${pem}" | awk 'NF{printf "%s%s", $0, "\\n"}')"
tmp="$(mktemp "${envfile}.XXXXXX")"
trap 'rm -f "${tmp}"' EXIT
# ENVIRON keeps the backslash-n sequences literal (awk -v would interpret them)
CA_VALUE="${value}" awk '
  BEGIN { line = "DATABASE_TLS_CA_PEM=\"" ENVIRON["CA_VALUE"] "\""; done = 0 }
  /^DATABASE_TLS_CA_PEM=/ { if (!done) { print line; done = 1 }; next }
  { print }
  END { if (!done) print line }
' "${envfile}" > "${tmp}"
chmod --reference="${envfile}" "${tmp}" 2>/dev/null || chmod 600 "${tmp}"
mv "${tmp}" "${envfile}"
trap - EXIT
echo "ok    DATABASE_TLS_CA_PEM updated in ${envfile} (value not shown)"
