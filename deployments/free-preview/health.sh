#!/usr/bin/env bash
set -Eeuo pipefail

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
runtime_env="${script_dir}/runtime.env"

if [[ ! -f "${runtime_env}" ]]; then
  echo "Missing ${runtime_env}." >&2
  exit 1
fi

compose() {
  docker compose \
    --project-directory "${script_dir}" \
    --env-file "${runtime_env}" \
    --file "${script_dir}/compose.yaml" \
    "$@"
}

env_value() {
  local key="${1:?key is required}"
  awk -F= -v wanted="${key}" '$1 == wanted { sub(/^[^=]*=/, ""); print; exit }' "${runtime_env}"
}

compose ps
api_domain="$(env_value API_DOMAIN)"
curl --fail --silent --show-error "https://${api_domain}/healthz"
printf '\n'

services=(
  auth-service:8001 tenant-service:8002 ai-host-service:8003
  stream-service:8004 platform-connector-service:8005
  ai-connector-service:8006 realtime-gateway:8007 usage-service:8008
  analytics-service:8009 moderation-service:8010 audit-service:8011
  customer-service:8012
)

for item in "${services[@]}"; do
  service_name="${item%%:*}"
  port="${item##*:}"
  container_id="$(compose ps -q "${service_name}")"
  if docker exec "${container_id}" curl -fsS "http://127.0.0.1:${port}/readyz" >/dev/null 2>&1; then
    printf '%-30s %s\n' "${service_name}" "READY"
  else
    printf '%-30s %s\n' "${service_name}" "DEGRADED"
  fi
done
