#!/usr/bin/env bash
set -Eeuo pipefail

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
env_file="${script_dir}/runtime.env"
require_partners=false

for argument in "$@"; do
  case "${argument}" in
    --require-partners) require_partners=true ;;
    *)
      echo "Usage: $0 [--require-partners]" >&2
      exit 2
      ;;
  esac
done

if [[ ! -f "${env_file}" ]]; then
  echo "Missing ${env_file}. Run ./configure-secrets.sh first." >&2
  exit 1
fi

value_for() {
  local name="${1:?variable name is required}"
  awk -v wanted="${name}" '
    index($0, wanted "=") == 1 { print substr($0, length(wanted) + 2); exit }
  ' "${env_file}"
}

is_configured() {
  local value
  value="$(value_for "${1:?variable name is required}")"
  [[ -n "${value}" ]] &&
    [[ ! "${value,,}" =~ ^(replace|change-me|todo|example|your-) ]] &&
    [[ ! "${value,,}" =~ unconfigured\.invalid ]]
}

missing_variables() {
  local missing=()
  local variable_name
  for variable_name in "$@"; do
    if ! is_configured "${variable_name}"; then
      missing+=("${variable_name}")
    fi
  done
  local IFS=,
  printf '%s' "${missing[*]}"
}

failures=0

check_group() {
  local blocking="${1:?blocking flag is required}"
  local label="${2:?label is required}"
  local portal="${3:?portal is required}"
  shift 3
  local missing
  missing="$(missing_variables "$@")"
  if [[ -z "${missing}" ]]; then
    echo "[READY] ${label}"
    return
  fi

  if [[ "${blocking}" == "true" ]]; then
    echo "[MISSING] ${label}"
    failures=$((failures + 1))
  else
    echo "[OPTIONAL] ${label}"
  fi
  echo "  Variables: ${missing}"
  echo "  Portal: ${portal}"
}

echo "Livento platform configuration audit"
echo "Secret values are never displayed."
echo

check_group true "Livento-managed secrets" "Run ./configure-secrets.sh" \
  PLATFORM_TOKEN_ENCRYPTION_KEY PLATFORM_CONNECTOR_INTERNAL_SECRET \
  PLATFORM_OAUTH_STATE_SECRET PLATFORM_OAUTH_ALLOWED_REDIRECT_ORIGINS \
  TIKTOK_OAUTH_STATE_SECRET FACEBOOK_WEBHOOK_VERIFY_TOKEN \
  INSTAGRAM_WEBHOOK_VERIFY_TOKEN YOUTUBE_WEBHOOK_VERIFY_TOKEN \
  YOUTUBE_WEBHOOK_SECRET TWITCH_EVENTSUB_SECRET SHOPEE_PUSH_SECRET \
  LAZADA_WEBHOOK_SECRET ZALO_OA_WEBHOOK_SECRET X_WEBHOOK_SECRET \
  LINKEDIN_WEBHOOK_SECRET KICK_WEBHOOK_SECRET CUSTOM_PLATFORM_WEBHOOK_SECRET

check_group true "TikTok" "https://developers.tiktok.com/app/7649959505186834448/pending" \
  TIKTOK_CLIENT_KEY TIKTOK_CLIENT_SECRET
check_group true "TikTok Shop" "https://partner.tiktokshop.com/" \
  TIKTOK_SHOP_APP_KEY TIKTOK_SHOP_APP_SECRET TIKTOK_SHOP_SERVICE_ID
check_group true "YouTube" "https://console.cloud.google.com/apis/credentials" \
  GOOGLE_CLIENT_ID GOOGLE_CLIENT_SECRET
check_group true "Facebook" "https://developers.facebook.com/apps/" \
  FACEBOOK_APP_ID FACEBOOK_APP_SECRET FACEBOOK_GRAPH_API_VERSION
check_group true "Twitch" "https://dev.twitch.tv/console/apps" \
  TWITCH_CLIENT_ID TWITCH_CLIENT_SECRET

check_group "${require_partners}" "Shopee" "https://open.shopee.com/" \
  SHOPEE_PARTNER_ID SHOPEE_PARTNER_KEY
check_group "${require_partners}" "Lazada" "https://open.lazada.com/" \
  LAZADA_APP_KEY LAZADA_APP_SECRET
check_group "${require_partners}" "Zalo OA" "https://developers.zalo.me/" \
  ZALO_APP_ID ZALO_APP_SECRET
check_group "${require_partners}" "X" "https://developer.x.com/en/portal/dashboard" \
  X_CLIENT_ID X_CLIENT_SECRET
check_group "${require_partners}" "LinkedIn" "https://www.linkedin.com/developers/apps" \
  LINKEDIN_CLIENT_ID LINKEDIN_CLIENT_SECRET
check_group "${require_partners}" "Kick" "https://dev.kick.com/" \
  KICK_CLIENT_ID KICK_CLIENT_SECRET

echo
echo "OAuth callbacks:"
echo "  TikTok: https://livento.vercel.app/tiktok/oauth/callback"
echo "  YouTube, Facebook, Twitch, TikTok Shop: https://livento.vercel.app/platforms/oauth/callback"
echo "Webhook callbacks (replace the API domain if needed):"
echo "  https://api.livento.me/api/v1/webhook/{tiktok,facebook,youtube,twitch}"

if (( failures > 0 )); then
  echo
  echo "Configuration is incomplete for ${failures} required area(s)."
  exit 1
fi

echo
echo "All required platform credentials are configured. Keep approval and live flags disabled until provider approval and an end-to-end sandbox test are complete."
