#!/usr/bin/env bash
set -Eeuo pipefail
umask 077

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
env_file="${script_dir}/runtime.env"
credential_name="${1:-}"

usage() {
  echo "Usage: $0 CREDENTIAL_NAME" >&2
  echo "Run $0 --list to show supported names." >&2
}

supported_credentials=(
  TIKTOK_CLIENT_KEY TIKTOK_CLIENT_SECRET
  TIKTOK_SHOP_APP_KEY TIKTOK_SHOP_APP_SECRET TIKTOK_SHOP_SERVICE_ID
  GOOGLE_CLIENT_ID GOOGLE_CLIENT_SECRET
  FACEBOOK_APP_ID FACEBOOK_APP_SECRET FACEBOOK_GRAPH_API_VERSION
  TWITCH_CLIENT_ID TWITCH_CLIENT_SECRET
  SHOPEE_PARTNER_ID SHOPEE_PARTNER_KEY
  LAZADA_APP_KEY LAZADA_APP_SECRET
  ZALO_APP_ID ZALO_APP_SECRET
  X_CLIENT_ID X_CLIENT_SECRET
  LINKEDIN_CLIENT_ID LINKEDIN_CLIENT_SECRET
  KICK_CLIENT_ID KICK_CLIENT_SECRET
  BROADCAST_RTMP_ALLOWED_HOST_SUFFIXES
)

if [[ "${credential_name}" == "--list" ]]; then
  printf '%s\n' "${supported_credentials[@]}"
  exit 0
fi
if [[ -z "${credential_name}" || $# -ne 1 ]]; then
  usage
  exit 2
fi

supported=false
for candidate in "${supported_credentials[@]}"; do
  if [[ "${candidate}" == "${credential_name}" ]]; then
    supported=true
    break
  fi
done
if [[ "${supported}" != "true" ]]; then
  echo "Unsupported credential name: ${credential_name}" >&2
  usage
  exit 2
fi
if [[ ! -f "${env_file}" ]]; then
  echo "Missing ${env_file}. Run ./configure-secrets.sh first." >&2
  exit 1
fi

read -r -s -p "Enter ${credential_name} (hidden): " credential_value
printf '\n' >&2
if [[ -z "${credential_value}" ]]; then
  echo "${credential_name} cannot be empty." >&2
  exit 1
fi
if [[ "${credential_value}" == *$'\n'* || "${credential_value}" == *$'\r'* ]]; then
  echo "${credential_name} must be a single-line value." >&2
  exit 1
fi
if [[ "${credential_name}" == "BROADCAST_RTMP_ALLOWED_HOST_SUFFIXES" &&
      ! "${credential_value}" =~ ^\.?[a-z0-9.-]+(,\.?[a-z0-9.-]+)*$ ]]; then
  echo "RTMP allowlist must contain lowercase host suffixes separated by commas, without schemes, paths or credentials." >&2
  exit 1
fi

temp_path="$(mktemp "${script_dir}/.runtime.env.XXXXXX")"
cleanup() {
  credential_value=""
  rm -f -- "${temp_path}"
}
trap cleanup EXIT

found=false
while IFS= read -r line || [[ -n "${line}" ]]; do
  if [[ "${line}" == "${credential_name}="* ]]; then
    printf '%s=%s\n' "${credential_name}" "${credential_value}" >> "${temp_path}"
    found=true
  else
    printf '%s\n' "${line}" >> "${temp_path}"
  fi
done < "${env_file}"

if [[ "${found}" != "true" ]]; then
  printf '%s=%s\n' "${credential_name}" "${credential_value}" >> "${temp_path}"
fi

chmod 600 "${temp_path}"
mv -f -- "${temp_path}" "${env_file}"
trap - EXIT
credential_value=""

echo "Updated ${credential_name} in ${env_file} without printing its value."
echo "Run ./check-platform-config.sh, then restart platform-connector-service after each complete credential set."
