#!/usr/bin/env bash
set -Eeuo pipefail
umask 077

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
runtime_env="${script_dir}/runtime.env"
compose_file="${script_dir}/compose.yaml"
release_dir="${script_dir}/.releases"
requested_tag=""

while [[ $# -gt 0 ]]; do
  case "$1" in
    --tag)
      requested_tag="${2:-}"
      shift 2
      ;;
    *)
      echo "Usage: $0 [--tag IMMUTABLE_IMAGE_TAG]" >&2
      exit 2
      ;;
  esac
done

if [[ ! -f "${runtime_env}" ]]; then
  echo "Missing ${runtime_env}. Run ./configure-secrets.sh first." >&2
  exit 1
fi

permissions="$(stat -c '%a' "${runtime_env}")"
if [[ "${permissions}" != "600" && "${permissions}" != "400" ]]; then
  echo "${runtime_env} must have permission 600 or 400; current permission is ${permissions}." >&2
  exit 1
fi

for command_name in docker curl awk date; do
  if ! command -v "${command_name}" >/dev/null 2>&1; then
    echo "Required command '${command_name}' was not found." >&2
    exit 1
  fi
done
docker info >/dev/null
docker compose version >/dev/null

env_value() {
  local key="${1:?key is required}"
  awk -F= -v wanted="${key}" '$1 == wanted { sub(/^[^=]*=/, ""); print; exit }' "${runtime_env}"
}

image_tag="${requested_tag:-$(env_value LIVENTO_IMAGE_TAG)}"
api_domain="$(env_value API_DOMAIN)"
ai_configured="$(env_value AI_RUNTIME_CONFIGURED)"
if [[ -z "${image_tag}" || ! "${image_tag}" =~ ^[A-Za-z0-9._-]+$ ]]; then
  echo "A valid immutable image tag is required." >&2
  exit 1
fi
if [[ -z "${api_domain}" ]]; then
  echo "API_DOMAIN is missing from runtime.env." >&2
  exit 1
fi

read -r -p "GitHub username for GHCR [wuaghy]: " github_user
github_user="${github_user:-wuaghy}"
read -r -s -p "GitHub token with read:packages (input hidden): " ghcr_token
printf '\n' >&2
if [[ -z "${ghcr_token}" ]]; then
  echo "A GHCR token is required because the package is private." >&2
  exit 1
fi

printf '%s' "${ghcr_token}" | docker login ghcr.io --username "${github_user}" --password-stdin >/dev/null
unset ghcr_token
logout_registry() {
  docker logout ghcr.io >/dev/null 2>&1 || true
}
trap logout_registry EXIT

compose() {
  LIVENTO_IMAGE_TAG="${image_tag}" docker compose \
    --project-directory "${script_dir}" \
    --env-file "${runtime_env}" \
    --file "${compose_file}" \
    "$@"
}

compose config --quiet
mkdir -p "${release_dir}"
previous_tag=""
if [[ -f "${release_dir}/current" ]]; then
  previous_tag="$(tr -d '\r\n' < "${release_dir}/current")"
fi

echo "Pulling Livento release '${image_tag}'..."
compose pull
echo "Starting Livento services..."
compose up -d --remove-orphans

deadline=$((SECONDS + 600))
services=(
  redis kafka clickhouse
  auth-service tenant-service ai-host-service stream-service
  platform-connector-service ai-connector-service realtime-gateway
  usage-service analytics-service moderation-service audit-service
  customer-service gateway
)

while true; do
  pending=()
  failed=()
  for service_name in "${services[@]}"; do
    container_id="$(compose ps -q "${service_name}")"
    if [[ -z "${container_id}" ]]; then
      pending+=("${service_name}:missing")
      continue
    fi
    status="$(docker inspect --format '{{if .State.Health}}{{.State.Health.Status}}{{else}}{{.State.Status}}{{end}}' "${container_id}")"
    case "${status}" in
      healthy|running)
        ;;
      unhealthy|exited|dead)
        failed+=("${service_name}:${status}")
        ;;
      *)
        pending+=("${service_name}:${status}")
        ;;
    esac
  done

  if [[ ${#failed[@]} -gt 0 ]]; then
    echo "Deployment failed: ${failed[*]}" >&2
    compose ps >&2
    compose logs --tail 120 "${failed[@]%%:*}" >&2 || true
    exit 1
  fi
  if [[ ${#pending[@]} -eq 0 ]]; then
    break
  fi
  if (( SECONDS >= deadline )); then
    echo "Timed out waiting for healthy services: ${pending[*]}" >&2
    compose ps >&2
    exit 1
  fi
  sleep 5
done

echo "Checking public HTTPS gateway..."
curl --fail --silent --show-error --retry 12 --retry-delay 5 \
  "https://${api_domain}/healthz" >/dev/null

if [[ "${ai_configured}" == "true" ]]; then
  ai_container="$(compose ps -q ai-connector-service)"
  docker exec "${ai_container}" curl -fsS http://127.0.0.1:8006/readyz >/dev/null
else
  echo "AI runtime is intentionally unconfigured; AI readiness remains degraded and calls fail closed."
fi

if [[ -n "${previous_tag}" && "${previous_tag}" != "${image_tag}" ]]; then
  printf '%s\n' "${previous_tag}" > "${release_dir}/previous"
fi
printf '%s\n' "${image_tag}" > "${release_dir}/current"
printf '%s\t%s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "${image_tag}" >> "${release_dir}/history"
chmod 600 "${release_dir}/current" "${release_dir}/history"
[[ ! -f "${release_dir}/previous" ]] || chmod 600 "${release_dir}/previous"

echo "Livento release '${image_tag}' is healthy at https://${api_domain}."
