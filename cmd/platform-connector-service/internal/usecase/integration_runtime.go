package usecase

import (
	"strings"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/pkg/config"
)

type PlatformRuntimeConfig struct {
	CredentialsConfigured bool
	WebhookConfigured     bool
	RTMPEnabled           bool
	PartnerApproved       bool
	MissingConfiguration  []string
}

func LoadPlatformRuntimeConfig() map[string]PlatformRuntimeConfig {
	facebookAppID := config.GetEnv("FACEBOOK_APP_ID", "")
	facebookSecret := config.GetEnv("FACEBOOK_APP_SECRET", "")
	platformStateSecret := config.GetEnv("PLATFORM_OAUTH_STATE_SECRET", config.GetEnv("TIKTOK_OAUTH_STATE_SECRET", ""))
	platformRedirectOrigins := config.GetEnv("PLATFORM_OAUTH_ALLOWED_REDIRECT_ORIGINS", config.GetEnv("PUBLIC_WEB_URL", ""))
	twitchCallbackURL := config.GetEnv("TWITCH_EVENTSUB_CALLBACK_URL", "")
	if strings.TrimSpace(twitchCallbackURL) == "" {
		twitchCallbackURL = strings.TrimRight(config.GetEnv("PUBLIC_BASE_URL", ""), "/") + "/api/v1/webhook/twitch"
	}
	twitchWebhookConfigured := envBool("TWITCH_EVENTSUB_MANAGER_ENABLED") &&
		strings.TrimSpace(config.GetEnv("TWITCH_EVENTSUB_SECRET", "")) != "" &&
		strings.HasPrefix(strings.ToLower(strings.TrimSpace(twitchCallbackURL)), "https://")

	return map[string]PlatformRuntimeConfig{
		domain.PlatformTikTok: runtimeConfig(
			[]envRequirement{{"TIKTOK_CLIENT_KEY", config.GetEnv("TIKTOK_CLIENT_KEY", "")}, {"TIKTOK_CLIENT_SECRET", config.GetEnv("TIKTOK_CLIENT_SECRET", "")}},
			config.GetEnv("TIKTOK_WEBHOOK_VERIFY_TOKEN", "") != "" || config.GetEnv("TIKTOK_CLIENT_SECRET", "") != "",
			envBool("TIKTOK_LIVE_RTMP_ENABLED"), envBool("TIKTOK_LIVE_PARTNER_APPROVED"),
		),
		domain.PlatformTikTokShop: runtimeConfig(
			[]envRequirement{
				{"TIKTOK_SHOP_APP_KEY", config.GetEnv("TIKTOK_SHOP_APP_KEY", "")},
				{"TIKTOK_SHOP_APP_SECRET", config.GetEnv("TIKTOK_SHOP_APP_SECRET", "")},
				{"TIKTOK_SHOP_SERVICE_ID", config.GetEnv("TIKTOK_SHOP_SERVICE_ID", "")},
				{"PLATFORM_OAUTH_STATE_SECRET", platformStateSecret},
				{"PLATFORM_OAUTH_ALLOWED_REDIRECT_ORIGINS", platformRedirectOrigins},
			},
			envBool("TIKTOK_SHOP_WEBHOOK_CONFIGURED"), false, envBool("TIKTOK_SHOP_APP_APPROVED"),
		),
		domain.PlatformYouTube: runtimeConfig(
			[]envRequirement{{"GOOGLE_CLIENT_ID", config.GetEnv("GOOGLE_CLIENT_ID", "")}, {"GOOGLE_CLIENT_SECRET", config.GetEnv("GOOGLE_CLIENT_SECRET", "")}, {"PLATFORM_OAUTH_STATE_SECRET", platformStateSecret}, {"PLATFORM_OAUTH_ALLOWED_REDIRECT_ORIGINS", platformRedirectOrigins}},
			config.GetEnv("YOUTUBE_WEBHOOK_SECRET", "") != "", true, true,
		),
		domain.PlatformFacebook: runtimeConfig(
			[]envRequirement{{"FACEBOOK_APP_ID", facebookAppID}, {"FACEBOOK_APP_SECRET", facebookSecret}, {"FACEBOOK_GRAPH_API_VERSION", config.GetEnv("FACEBOOK_GRAPH_API_VERSION", "")}, {"PLATFORM_OAUTH_STATE_SECRET", platformStateSecret}, {"PLATFORM_OAUTH_ALLOWED_REDIRECT_ORIGINS", platformRedirectOrigins}},
			config.GetEnv("FACEBOOK_WEBHOOK_VERIFY_TOKEN", "") != "" && facebookSecret != "",
			envBool("FACEBOOK_LIVE_RTMP_ENABLED"), envBool("FACEBOOK_LIVE_APP_REVIEW_APPROVED"),
		),
		domain.PlatformInstagram: runtimeConfig(
			[]envRequirement{{"FACEBOOK_APP_ID", facebookAppID}, {"FACEBOOK_APP_SECRET", facebookSecret}},
			config.GetEnv("INSTAGRAM_WEBHOOK_VERIFY_TOKEN", "") != "" && facebookSecret != "",
			envBool("INSTAGRAM_LIVE_RTMP_ENABLED"), envBool("INSTAGRAM_APP_REVIEW_APPROVED"),
		),
		domain.PlatformTwitch: runtimeConfig(
			[]envRequirement{{"TWITCH_CLIENT_ID", config.GetEnv("TWITCH_CLIENT_ID", "")}, {"TWITCH_CLIENT_SECRET", config.GetEnv("TWITCH_CLIENT_SECRET", "")}, {"PLATFORM_OAUTH_STATE_SECRET", platformStateSecret}, {"PLATFORM_OAUTH_ALLOWED_REDIRECT_ORIGINS", platformRedirectOrigins}},
			twitchWebhookConfigured, true, true,
		),
		domain.PlatformShopee: runtimeConfig(
			[]envRequirement{{"SHOPEE_PARTNER_ID", config.GetEnv("SHOPEE_PARTNER_ID", "")}, {"SHOPEE_PARTNER_KEY", config.GetEnv("SHOPEE_PARTNER_KEY", "")}},
			config.GetEnv("SHOPEE_PUSH_SECRET", "") != "", envBool("SHOPEE_LIVE_RTMP_ENABLED"), envBool("SHOPEE_LIVE_PARTNER_APPROVED"),
		),
		domain.PlatformLazada: runtimeConfig(
			[]envRequirement{{"LAZADA_APP_KEY", config.GetEnv("LAZADA_APP_KEY", "")}, {"LAZADA_APP_SECRET", config.GetEnv("LAZADA_APP_SECRET", "")}},
			config.GetEnv("LAZADA_WEBHOOK_SECRET", "") != "", envBool("LAZADA_LIVE_RTMP_ENABLED"), envBool("LAZADA_LIVE_PARTNER_APPROVED"),
		),
		domain.PlatformZalo: runtimeConfig(
			[]envRequirement{{"ZALO_APP_ID", config.GetEnv("ZALO_APP_ID", "")}, {"ZALO_APP_SECRET", config.GetEnv("ZALO_APP_SECRET", "")}},
			config.GetEnv("ZALO_OA_WEBHOOK_SECRET", "") != "", false, true,
		),
		domain.PlatformX: runtimeConfig(
			[]envRequirement{{"X_CLIENT_ID", config.GetEnv("X_CLIENT_ID", "")}, {"X_CLIENT_SECRET", config.GetEnv("X_CLIENT_SECRET", "")}},
			config.GetEnv("X_WEBHOOK_SECRET", "") != "", envBool("X_LIVE_RTMP_ENABLED"), envBool("X_LIVE_PARTNER_APPROVED"),
		),
		domain.PlatformLinkedIn: runtimeConfig(
			[]envRequirement{{"LINKEDIN_CLIENT_ID", config.GetEnv("LINKEDIN_CLIENT_ID", "")}, {"LINKEDIN_CLIENT_SECRET", config.GetEnv("LINKEDIN_CLIENT_SECRET", "")}},
			config.GetEnv("LINKEDIN_WEBHOOK_SECRET", "") != "", envBool("LINKEDIN_LIVE_RTMP_ENABLED"), envBool("LINKEDIN_LIVE_PARTNER_APPROVED"),
		),
		domain.PlatformKick: runtimeConfig(
			[]envRequirement{{"KICK_CLIENT_ID", config.GetEnv("KICK_CLIENT_ID", "")}, {"KICK_CLIENT_SECRET", config.GetEnv("KICK_CLIENT_SECRET", "")}},
			config.GetEnv("KICK_WEBHOOK_SECRET", "") != "", true, true,
		),
		domain.PlatformCustom: {
			CredentialsConfigured: true,
			WebhookConfigured:     config.GetEnv("CUSTOM_PLATFORM_WEBHOOK_SECRET", "") != "",
			RTMPEnabled:           true,
			PartnerApproved:       true,
		},
	}
}

type envRequirement struct {
	name  string
	value string
}

func runtimeConfig(required []envRequirement, webhook, rtmp, approved bool) PlatformRuntimeConfig {
	required = append(required, envRequirement{
		"PLATFORM_TOKEN_ENCRYPTION_KEY",
		config.GetEnv("PLATFORM_TOKEN_ENCRYPTION_KEY", ""),
	})
	missing := make([]string, 0, len(required))
	for _, item := range required {
		if strings.TrimSpace(item.value) == "" {
			missing = append(missing, item.name)
		}
	}
	return PlatformRuntimeConfig{
		CredentialsConfigured: len(missing) == 0,
		WebhookConfigured:     webhook,
		RTMPEnabled:           rtmp,
		PartnerApproved:       approved,
		MissingConfiguration:  missing,
	}
}

func envBool(key string) bool {
	return strings.EqualFold(strings.TrimSpace(config.GetEnv(key, "false")), "true")
}
