#!/usr/bin/env bash
set -Eeuo pipefail
umask 077

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
output_path="${script_dir}/runtime.env"
force=false

if [[ "${1:-}" == "--force" ]]; then
  force=true
elif [[ -n "${1:-}" ]]; then
  echo "Usage: $0 [--force]" >&2
  exit 2
fi

if [[ -e "${output_path}" && "${force}" != "true" ]]; then
  echo "${output_path} already exists. Refusing to rotate secrets implicitly." >&2
  echo "Back it up and pass --force only for an intentional full secret rotation." >&2
  exit 1
fi

for command_name in openssl tr chmod mv mktemp; do
  if ! command -v "${command_name}" >/dev/null 2>&1; then
    echo "Required command '${command_name}' was not found." >&2
    exit 1
  fi
done

random_urlsafe() {
  local byte_count="${1:?byte count is required}"
  openssl rand -base64 "${byte_count}" | tr -d '\n=' | tr '/+' '_-'
}

prompt_default() {
  local prompt="${1:?prompt is required}"
  local default_value="${2:-}"
  local result
  read -r -p "${prompt} [${default_value}]: " result
  printf '%s' "${result:-${default_value}}"
}

prompt_secret() {
  local prompt="${1:?prompt is required}"
  local result
  read -r -s -p "${prompt}: " result
  printf '\n' >&2
  printf '%s' "${result}"
}

validate_single_line() {
  local name="${1:?name is required}"
  local value="${2-}"
  if [[ "${value}" == *$'\n'* || "${value}" == *$'\r'* ]]; then
    echo "${name} must be a single-line value." >&2
    exit 1
  fi
}

api_domain="$(prompt_default "API domain" "api.livento.me")"
livekit_domain="$(prompt_default "LiveKit domain" "live.livento.me")"
public_web_url="$(prompt_default "Vercel web URL" "https://livento.vercel.app")"
acme_email="$(prompt_default "Email for TLS certificate notices" "")"
image_tag="$(prompt_default "GHCR image tag (use a short commit SHA to pin the release)" "main")"
database_url="$(prompt_secret "Neon pooled PostgreSQL URL")"

if [[ ! "${api_domain}" =~ ^[a-z0-9.-]+$ || ! "${livekit_domain}" =~ ^[a-z0-9.-]+$ ]]; then
  echo "API and LiveKit domains may contain only lowercase letters, digits, dots and hyphens." >&2
  exit 1
fi
if [[ ! "${public_web_url}" =~ ^https://[^/]+/?$ ]]; then
  echo "The public web URL must be an HTTPS origin without a path." >&2
  exit 1
fi
public_web_url="${public_web_url%/}"
if [[ ! "${database_url}" =~ ^postgres(ql)?:// ]]; then
  echo "DATABASE_URL must be a PostgreSQL URL." >&2
  exit 1
fi
if [[ "${database_url}" != *"sslmode=require"* && "${database_url}" != *"sslmode=verify-full"* ]]; then
  echo "DATABASE_URL must require TLS with sslmode=require or sslmode=verify-full." >&2
  exit 1
fi
if [[ -z "${acme_email}" || "${acme_email}" != *@* ]]; then
  echo "A valid ACME email address is required." >&2
  exit 1
fi
if [[ ! "${image_tag}" =~ ^[A-Za-z0-9._-]+$ ]]; then
  echo "The image tag contains unsupported characters." >&2
  exit 1
fi

ai_runtime_url="$(prompt_default "AI runtime HTTPS URL (leave blank until deployed)" "")"
ai_runtime_configured=false
ai_runtime_viewer_token="$(random_urlsafe 48)"
ai_runtime_admin_token="$(random_urlsafe 48)"
ai_runtime_internal_token=""
if [[ -n "${ai_runtime_url}" ]]; then
  if [[ ! "${ai_runtime_url}" =~ ^https:// ]]; then
    echo "AI runtime URL must use HTTPS." >&2
    exit 1
  fi
  ai_runtime_viewer_token="$(prompt_secret "AI runtime viewer token")"
  ai_runtime_admin_token="$(prompt_secret "AI runtime admin token")"
  ai_runtime_internal_token="$(prompt_secret "AI runtime internal token (optional, Runtime AVATAR_INTERNAL_TOKEN)")"
  if [[ -z "${ai_runtime_viewer_token}" || -z "${ai_runtime_admin_token}" ]]; then
    echo "AI runtime viewer and admin tokens are required when the AI runtime URL is configured." >&2
    exit 1
  fi
  ai_runtime_configured=true
else
  ai_runtime_url="https://ai-runtime-unconfigured.invalid"
fi

liveavatar_enabled=false
liveavatar_api_key=""
liveavatar_llm_url=""
liveavatar_llm_api_key=""
liveavatar_llm_model=""
liveavatar_tts_url=""
liveavatar_tts_api_key=""
liveavatar_tts_model=""
enable_liveavatar="$(prompt_default "Enable LiveAvatar LITE Sandbox now? (yes/no)" "no")"
if [[ "${enable_liveavatar,,}" == "yes" ]]; then
  liveavatar_api_key="$(prompt_secret "LiveAvatar API key")"
  liveavatar_llm_url="$(prompt_default "OpenAI-compatible LLM HTTPS base URL" "")"
  liveavatar_llm_api_key="$(prompt_secret "OpenAI-compatible LLM API key")"
  liveavatar_llm_model="$(prompt_default "LLM model ID" "")"
  liveavatar_tts_url="$(prompt_default "OpenAI-compatible TTS HTTPS base URL" "")"
  liveavatar_tts_api_key="$(prompt_secret "OpenAI-compatible TTS API key")"
  liveavatar_tts_model="$(prompt_default "TTS model ID" "")"
  if [[ -z "${liveavatar_api_key}" || -z "${liveavatar_llm_api_key}" ||
        -z "${liveavatar_llm_model}" || -z "${liveavatar_tts_api_key}" ||
        -z "${liveavatar_tts_model}" ]]; then
    echo "LiveAvatar, LLM and TTS keys/models are all required when LiveAvatar is enabled." >&2
    exit 1
  fi
  if [[ ! "${liveavatar_llm_url}" =~ ^https:// || ! "${liveavatar_tts_url}" =~ ^https:// ]]; then
    echo "Deployed LLM and TTS base URLs must use HTTPS." >&2
    exit 1
  fi
  liveavatar_enabled=true
fi

tiktok_client_key="$(prompt_default "Rotated TikTok client key (optional)" "")"
tiktok_client_secret=""
if [[ -n "${tiktok_client_key}" ]]; then
  tiktok_client_secret="$(prompt_secret "NEW rotated TikTok client secret")"
  if [[ -z "${tiktok_client_secret}" ]]; then
    echo "TikTok client secret is required when the client key is configured." >&2
    exit 1
  fi
fi

tiktok_shop_app_key="$(prompt_default "TikTok Shop app key (optional)" "")"
tiktok_shop_app_secret=""
tiktok_shop_service_id=""
if [[ -n "${tiktok_shop_app_key}" ]]; then
  tiktok_shop_app_secret="$(prompt_secret "TikTok Shop app secret")"
  tiktok_shop_service_id="$(prompt_default "TikTok Shop service ID" "")"
  if [[ -z "${tiktok_shop_app_secret}" || -z "${tiktok_shop_service_id}" ]]; then
    echo "TikTok Shop app secret and service ID are required when its app key is configured." >&2
    exit 1
  fi
fi

google_client_id="$(prompt_default "Google OAuth client ID for YouTube (optional)" "")"
google_client_secret=""
if [[ -n "${google_client_id}" ]]; then
  google_client_secret="$(prompt_secret "Google OAuth client secret")"
  if [[ -z "${google_client_secret}" ]]; then
    echo "Google OAuth client secret is required when its client ID is configured." >&2
    exit 1
  fi
fi

facebook_app_id="$(prompt_default "Meta app ID for Facebook (optional)" "")"
facebook_app_secret=""
facebook_graph_api_version=""
if [[ -n "${facebook_app_id}" ]]; then
  facebook_app_secret="$(prompt_secret "Meta app secret")"
  facebook_graph_api_version="$(prompt_default "Supported Meta Graph API version shown by your app (for example vXX.X)" "")"
  if [[ -z "${facebook_app_secret}" || -z "${facebook_graph_api_version}" ]]; then
    echo "Meta app secret and an explicitly selected Graph API version are required when its app ID is configured." >&2
    exit 1
  fi
fi

twitch_client_id="$(prompt_default "Twitch client ID (optional)" "")"
twitch_client_secret=""
if [[ -n "${twitch_client_id}" ]]; then
  twitch_client_secret="$(prompt_secret "Twitch client secret")"
  if [[ -z "${twitch_client_secret}" ]]; then
    echo "Twitch client secret is required when its client ID is configured." >&2
    exit 1
  fi
fi

shopee_partner_id="$(prompt_default "Shopee partner ID (optional)" "")"
shopee_partner_key=""
if [[ -n "${shopee_partner_id}" ]]; then
  shopee_partner_key="$(prompt_secret "Shopee partner key")"
fi

lazada_app_key="$(prompt_default "Lazada app key (optional)" "")"
lazada_app_secret=""
if [[ -n "${lazada_app_key}" ]]; then
  lazada_app_secret="$(prompt_secret "Lazada app secret")"
fi

zalo_app_id="$(prompt_default "Zalo app ID (optional)" "")"
zalo_app_secret=""
if [[ -n "${zalo_app_id}" ]]; then
  zalo_app_secret="$(prompt_secret "Zalo app secret")"
fi

x_client_id="$(prompt_default "X client ID (optional)" "")"
x_client_secret=""
if [[ -n "${x_client_id}" ]]; then
  x_client_secret="$(prompt_secret "X client secret")"
fi

linkedin_client_id="$(prompt_default "LinkedIn client ID (optional)" "")"
linkedin_client_secret=""
if [[ -n "${linkedin_client_id}" ]]; then
  linkedin_client_secret="$(prompt_secret "LinkedIn client secret")"
fi

kick_client_id="$(prompt_default "Kick client ID (optional)" "")"
kick_client_secret=""
if [[ -n "${kick_client_id}" ]]; then
  kick_client_secret="$(prompt_secret "Kick client secret")"
fi

rtmp_allowlist="$(prompt_default "Approved RTMP host suffixes, comma-separated (optional)" "")"

for item_name in \
  api_domain livekit_domain public_web_url acme_email image_tag database_url \
  ai_runtime_url ai_runtime_viewer_token ai_runtime_admin_token ai_runtime_internal_token \
  liveavatar_api_key liveavatar_llm_url liveavatar_llm_api_key liveavatar_llm_model \
  liveavatar_tts_url liveavatar_tts_api_key liveavatar_tts_model \
  tiktok_client_key tiktok_client_secret \
  tiktok_shop_app_key tiktok_shop_app_secret tiktok_shop_service_id \
  google_client_id google_client_secret facebook_app_id facebook_app_secret \
  facebook_graph_api_version twitch_client_id twitch_client_secret \
  shopee_partner_id shopee_partner_key lazada_app_key lazada_app_secret \
  zalo_app_id zalo_app_secret x_client_id x_client_secret \
  linkedin_client_id linkedin_client_secret kick_client_id kick_client_secret \
  rtmp_allowlist; do
  validate_single_line "${item_name}" "${!item_name}"
done

for credential_pair in \
  "shopee_partner_id:shopee_partner_key:Shopee" \
  "lazada_app_key:lazada_app_secret:Lazada" \
  "zalo_app_id:zalo_app_secret:Zalo" \
  "x_client_id:x_client_secret:X" \
  "linkedin_client_id:linkedin_client_secret:LinkedIn" \
  "kick_client_id:kick_client_secret:Kick"; do
  IFS=: read -r public_name secret_name provider_name <<< "${credential_pair}"
  if [[ -n "${!public_name}" && -z "${!secret_name}" ]]; then
    echo "${provider_name} secret/key is required when its public identifier is configured." >&2
    exit 1
  fi
done

jwt_secret="$(random_urlsafe 64)"
csrf_key="$(random_urlsafe 32)"
metrics_token="$(random_urlsafe 48)"
audit_secret="$(random_urlsafe 48)"
stream_secret="$(random_urlsafe 48)"
budget_secret="$(random_urlsafe 48)"
realtime_secret="$(random_urlsafe 48)"
platform_internal_secret="$(random_urlsafe 48)"
customer_internal_secret="$(random_urlsafe 48)"
platform_encryption_key="$(random_urlsafe 32)"
tiktok_state_secret="$(random_urlsafe 48)"
platform_state_secret="$(random_urlsafe 48)"
facebook_webhook_verify_token="$(random_urlsafe 48)"
instagram_webhook_verify_token="$(random_urlsafe 48)"
youtube_webhook_verify_token="$(random_urlsafe 48)"
youtube_webhook_secret="$(random_urlsafe 48)"
twitch_eventsub_secret="$(random_urlsafe 48)"
shopee_push_secret="$(random_urlsafe 48)"
lazada_webhook_secret="$(random_urlsafe 48)"
zalo_webhook_secret="$(random_urlsafe 48)"
x_webhook_secret="$(random_urlsafe 48)"
linkedin_webhook_secret="$(random_urlsafe 48)"
kick_webhook_secret="$(random_urlsafe 48)"
custom_platform_webhook_secret="$(random_urlsafe 48)"
analytics_salt="$(random_urlsafe 32)"
web_traffic_salt="$(random_urlsafe 32)"
clickhouse_password="$(random_urlsafe 32)"
livekit_api_key="lk_$(random_urlsafe 18)"
livekit_api_secret="$(random_urlsafe 48)"
ai_operator_secret="$(random_urlsafe 48)"
ai_media_secret="$(random_urlsafe 48)"
ai_webhook_secret="$(random_urlsafe 48)"

temp_path="$(mktemp "${script_dir}/.runtime.env.XXXXXX")"
cleanup() {
  rm -f -- "${temp_path}"
}
trap cleanup EXIT

{
  printf 'LIVENTO_IMAGE_REPOSITORY=%s\n' "${LIVENTO_IMAGE_REPOSITORY:-ghcr.io/yahsaveme/livento-api}"
  printf 'LIVENTO_IMAGE_TAG=%s\n' "${image_tag}"
  printf 'API_DOMAIN=%s\n' "${api_domain}"
  printf 'LIVEKIT_DOMAIN=%s\n' "${livekit_domain}"
  printf 'LIVEKIT_PUBLIC_URL=wss://%s\n' "${livekit_domain}"
  printf 'PUBLIC_WEB_URL=%s\n' "${public_web_url}"
  printf 'ACME_EMAIL=%s\n' "${acme_email}"
  printf 'DATABASE_URL=%s\n' "${database_url}"
  printf 'DB_MAX_OPEN_CONNS=4\nDB_MIN_CONNS=1\nDB_CONN_MAX_LIFETIME=15m\nLOG_LEVEL=info\n'
  printf 'JWT_SECRET=%s\n' "${jwt_secret}"
  printf 'CSRF_KEY=%s\n' "${csrf_key}"
  printf 'METRICS_BEARER_TOKEN=%s\n' "${metrics_token}"
  printf 'AUDIT_LOG_HMAC_SECRET=%s\n' "${audit_secret}"
  printf 'STREAM_SERVICE_WEBHOOK_SECRET=%s\n' "${stream_secret}"
  printf 'BUDGET_INTERNAL_SECRET=%s\n' "${budget_secret}"
  printf 'REALTIME_INTERNAL_SECRET=%s\n' "${realtime_secret}"
  printf 'PLATFORM_CONNECTOR_INTERNAL_SECRET=%s\n' "${platform_internal_secret}"
  printf 'CUSTOMER_INTERNAL_SECRET=%s\n' "${customer_internal_secret}"
  printf 'PLATFORM_TOKEN_ENCRYPTION_KEY=%s\n' "${platform_encryption_key}"
  printf 'PLATFORM_TOKEN_ENCRYPTION_PREVIOUS_KEYS=\n'
  printf 'TIKTOK_OAUTH_STATE_SECRET=%s\n' "${tiktok_state_secret}"
  printf 'PLATFORM_OAUTH_STATE_SECRET=%s\n' "${platform_state_secret}"
  printf 'PLATFORM_OAUTH_ALLOWED_REDIRECT_ORIGINS=%s\n' "${public_web_url}"
  printf 'ANALYTICS_VIEWER_HASH_SALT=%s\n' "${analytics_salt}"
  printf 'ANALYTICS_WEB_TRAFFIC_ENABLED=false\n'
  printf 'ANALYTICS_WEB_TRAFFIC_TENANT_ID=\n'
  printf 'ANALYTICS_WEB_TRAFFIC_SITE_ID=livento-web\n'
  printf 'ANALYTICS_WEB_TRAFFIC_VISITOR_HASH_SALT=%s\n' "${web_traffic_salt}"
  printf 'ANALYTICS_WEB_TRAFFIC_ALLOWED_ORIGINS=%s\n' "${public_web_url}"
  printf 'ANALYTICS_WEB_TRAFFIC_RATE_LIMIT_PER_MINUTE=120\n'
  printf 'ANALYTICS_WEB_TRAFFIC_RATE_LIMIT_FAIL_CLOSED=true\n'
  printf 'ANALYTICS_WEB_TRAFFIC_MAX_BODY_BYTES=32768\n'
  printf 'ANALYTICS_WEB_TRAFFIC_COOKIE_MAX_AGE_DAYS=90\n'
  printf 'CLICKHOUSE_DB=livento_analytics\nCLICKHOUSE_USER=livento_analytics\n'
  printf 'CLICKHOUSE_PASSWORD=%s\n' "${clickhouse_password}"
  printf 'LIVEKIT_API_KEY=%s\n' "${livekit_api_key}"
  printf 'LIVEKIT_API_SECRET=%s\n' "${livekit_api_secret}"
  printf 'AI_RUNTIME_CONFIGURED=%s\n' "${ai_runtime_configured}"
  printf 'AI_RUNTIME_BASE_URL=%s\n' "${ai_runtime_url}"
  printf 'AI_RUNTIME_VIEWER_TOKEN=%s\n' "${ai_runtime_viewer_token}"
  printf 'AI_RUNTIME_ADMIN_TOKEN=%s\n' "${ai_runtime_admin_token}"
  printf 'AI_RUNTIME_INTERNAL_TOKEN=%s\n' "${ai_runtime_internal_token}"
  printf 'AI_RUNTIME_OPERATOR_SECRET=%s\n' "${ai_operator_secret}"
  printf 'AI_RUNTIME_MEDIA_SECRET=%s\n' "${ai_media_secret}"
  printf 'AI_WEBHOOK_SECRET=%s\n' "${ai_webhook_secret}"
  printf 'LIVEAVATAR_ENABLED=%s\n' "${liveavatar_enabled}"
  printf 'LIVEAVATAR_API_BASE_URL=https://api.liveavatar.com\n'
  printf 'LIVEAVATAR_API_KEY=%s\n' "${liveavatar_api_key}"
  printf 'LIVEAVATAR_SANDBOX_DEFAULT=true\n'
  printf 'LIVEAVATAR_ALLOWED_WS_HOST_SUFFIXES=.liveavatar.com,.livekit.cloud\n'
  printf 'LIVEAVATAR_LLM_BASE_URL=%s\n' "${liveavatar_llm_url}"
  printf 'LIVEAVATAR_LLM_API_KEY=%s\n' "${liveavatar_llm_api_key}"
  printf 'LIVEAVATAR_LLM_MODEL=%s\n' "${liveavatar_llm_model}"
  printf 'LIVEAVATAR_TTS_BASE_URL=%s\n' "${liveavatar_tts_url}"
  printf 'LIVEAVATAR_TTS_API_KEY=%s\n' "${liveavatar_tts_api_key}"
  printf 'LIVEAVATAR_TTS_MODEL=%s\n' "${liveavatar_tts_model}"
  printf 'BROADCAST_RTMP_ALLOWED_HOST_SUFFIXES=%s\n' "${rtmp_allowlist}"
  printf 'TIKTOK_CLIENT_KEY=%s\n' "${tiktok_client_key}"
  printf 'TIKTOK_CLIENT_SECRET=%s\n' "${tiktok_client_secret}"
  printf 'TIKTOK_SCOPES=user.info.basic\n'
  printf 'TIKTOK_LIVE_RTMP_ENABLED=false\nTIKTOK_LIVE_PARTNER_APPROVED=false\n'
  printf 'TIKTOK_SHOP_APP_KEY=%s\n' "${tiktok_shop_app_key}"
  printf 'TIKTOK_SHOP_APP_SECRET=%s\n' "${tiktok_shop_app_secret}"
  printf 'TIKTOK_SHOP_SERVICE_ID=%s\n' "${tiktok_shop_service_id}"
  printf 'TIKTOK_SHOP_AUTHORIZATION_URL=https://services.tiktokshop.com/open/authorize\n'
  printf 'TIKTOK_SHOP_TOKEN_URL=https://auth.tiktok-shops.com/api/v2/token/get\n'
  printf 'TIKTOK_SHOP_REFRESH_TOKEN_URL=https://auth.tiktok-shops.com/api/v2/token/refresh\n'
  printf 'TIKTOK_SHOP_API_BASE_URL=https://open-api.tiktokglobalshop.com\n'
  printf 'TIKTOK_SHOP_APP_APPROVED=false\nTIKTOK_SHOP_WEBHOOK_CONFIGURED=false\n'
  printf 'FACEBOOK_APP_ID=%s\n' "${facebook_app_id}"
  printf 'FACEBOOK_APP_SECRET=%s\n' "${facebook_app_secret}"
  printf 'FACEBOOK_GRAPH_API_VERSION=%s\n' "${facebook_graph_api_version}"
  printf 'FACEBOOK_WEBHOOK_VERIFY_TOKEN=%s\n' "${facebook_webhook_verify_token}"
  printf 'FACEBOOK_LIVE_RTMP_ENABLED=false\nFACEBOOK_LIVE_APP_REVIEW_APPROVED=false\n'
  printf 'INSTAGRAM_WEBHOOK_VERIFY_TOKEN=%s\n' "${instagram_webhook_verify_token}"
  printf 'INSTAGRAM_LIVE_RTMP_ENABLED=false\nINSTAGRAM_APP_REVIEW_APPROVED=false\n'
  printf 'YOUTUBE_WEBHOOK_VERIFY_TOKEN=%s\n' "${youtube_webhook_verify_token}"
  printf 'YOUTUBE_WEBHOOK_SECRET=%s\n' "${youtube_webhook_secret}"
  printf 'GOOGLE_CLIENT_ID=%s\n' "${google_client_id}"
  printf 'GOOGLE_CLIENT_SECRET=%s\n' "${google_client_secret}"
  printf 'TWITCH_CLIENT_ID=%s\n' "${twitch_client_id}"
  printf 'TWITCH_CLIENT_SECRET=%s\n' "${twitch_client_secret}"
  printf 'TWITCH_EVENTSUB_SECRET=%s\n' "${twitch_eventsub_secret}"
  printf 'TWITCH_EVENTSUB_MANAGER_ENABLED=false\n'
  printf 'SHOPEE_PARTNER_ID=%s\n' "${shopee_partner_id}"
  printf 'SHOPEE_PARTNER_KEY=%s\n' "${shopee_partner_key}"
  printf 'SHOPEE_PUSH_SECRET=%s\n' "${shopee_push_secret}"
  printf 'SHOPEE_LIVE_PARTNER_APPROVED=false\nSHOPEE_LIVE_RTMP_ENABLED=false\n'
  printf 'LAZADA_APP_KEY=%s\n' "${lazada_app_key}"
  printf 'LAZADA_APP_SECRET=%s\n' "${lazada_app_secret}"
  printf 'LAZADA_WEBHOOK_SECRET=%s\n' "${lazada_webhook_secret}"
  printf 'LAZADA_LIVE_PARTNER_APPROVED=false\nLAZADA_LIVE_RTMP_ENABLED=false\n'
  printf 'ZALO_APP_ID=%s\n' "${zalo_app_id}"
  printf 'ZALO_APP_SECRET=%s\n' "${zalo_app_secret}"
  printf 'ZALO_OA_WEBHOOK_SECRET=%s\n' "${zalo_webhook_secret}"
  printf 'X_CLIENT_ID=%s\n' "${x_client_id}"
  printf 'X_CLIENT_SECRET=%s\n' "${x_client_secret}"
  printf 'X_WEBHOOK_SECRET=%s\n' "${x_webhook_secret}"
  printf 'X_LIVE_PARTNER_APPROVED=false\nX_LIVE_RTMP_ENABLED=false\n'
  printf 'LINKEDIN_CLIENT_ID=%s\n' "${linkedin_client_id}"
  printf 'LINKEDIN_CLIENT_SECRET=%s\n' "${linkedin_client_secret}"
  printf 'LINKEDIN_WEBHOOK_SECRET=%s\n' "${linkedin_webhook_secret}"
  printf 'LINKEDIN_LIVE_PARTNER_APPROVED=false\nLINKEDIN_LIVE_RTMP_ENABLED=false\n'
  printf 'KICK_CLIENT_ID=%s\n' "${kick_client_id}"
  printf 'KICK_CLIENT_SECRET=%s\n' "${kick_client_secret}"
  printf 'KICK_WEBHOOK_SECRET=%s\n' "${kick_webhook_secret}"
  printf 'CUSTOM_PLATFORM_WEBHOOK_SECRET=%s\n' "${custom_platform_webhook_secret}"
  printf 'SMTP_HOST=\nSMTP_PORT=587\nSMTP_USER=\nSMTP_PASS=\nSMTP_SENDER=\nSMTP_REPLY_TO=\n'
  printf 'SUPPORT_NOTIFICATION_EMAIL=\nSUPPORT_AI_API_URL=\nSUPPORT_AI_API_KEY=\nSUPPORT_AI_MODEL=\n'
  printf 'MOMO_ENDPOINT=\nMOMO_PARTNER_CODE=\nMOMO_ACCESS_KEY=\nMOMO_SECRET_KEY=\n'
  printf 'MOMO_PARTNER_NAME=\nMOMO_STORE_ID=\nMOMO_REQUEST_TYPE=\nPAYOS_ENDPOINT=\n'
  printf 'MOMO_ENABLED=false\n'
  printf 'PAYOS_ENABLED=false\n'
  printf 'PAYMENT_DEFAULT_PROVIDER=\n'
  printf 'PAYMENT_PROVIDER_PUBLIC_CONFIG={}\n'
} > "${temp_path}"

chmod 600 "${temp_path}"
mv -f -- "${temp_path}" "${output_path}"
trap - EXIT

echo "Generated ${output_path} with permission 600."
echo "No secret value was printed. Back up this file in an approved encrypted password manager."
