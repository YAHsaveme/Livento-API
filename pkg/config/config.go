package config

import (
	"os"
	"strconv"
	"strings"
	"time"
)

type DatabaseConfig struct {
	URL             string
	MaxOpenConns    int
	MinConns        int
	ConnMaxLifetime time.Duration
	TLSCACertPEM    string
	RequireTLS      bool
}

type RedisConfig struct {
	URL           string
	Password      string
	DB            int
	TLSCACertPEM  string
	TLSServerName string
	RequireTLS    bool
}

type KafkaConfig struct {
	Brokers                []string
	GroupID                string
	SecurityProtocol       string
	SASLMechanism          string
	SASLUsername           string
	SASLPassword           string
	TLSCACertPEM           string
	TLSServerName          string
	AllowAutoTopicCreation bool
	ConsumerMaxAttempts    int
	ConsumerInitialBackoff time.Duration
	ConsumerMaxBackoff     time.Duration
	DeadLetterEnabled      bool
	DeadLetterTopicSuffix  string
}

type JWTConfig struct {
	RequireAccountVerification bool
	Secret                     string
	Issuer                     string
	Audience                   string
	RequireTokenType           bool
	AccessTTL                  time.Duration
	RefreshTTL                 time.Duration
}

type GoogleOAuthConfig struct {
	ClientID     string
	ClientSecret string
	RedirectURL  string
}

type SMTPConfig struct {
	Host     string
	Port     int
	Username string
	Password string
	Sender   string
	ReplyTo  string
}

type TikTokOAuthConfig struct {
	ClientKey         string
	ClientSecret      string
	BaseURL           string
	AuthorizationURL  string
	RedirectURI       string
	Scopes            []string
	OAuthStateSecret  string
	LiveEmbedDomain   string
	LiveEmbedApproved bool
	LiveRTMPEnabled   bool
}

type PlatformWebhookConfig struct {
	TikTokClientSecret         string
	FacebookAppSecret          string
	FacebookWebhookVerifyToken string
	YouTubeWebhookVerifyToken  string
	YouTubeWebhookSecret       string
	TwitchEventSubSecret       string
}

type ServerConfig struct {
	Port     string
	LogLevel string
}

type HTTPServerConfig struct {
	AppEnv                string
	PublicBaseURL         string
	AllowedOrigins        []string
	AllowCredentials      bool
	CSRFKey               []byte
	MetricsBearerToken    string
	RateLimitGlobalMinute int
	RateLimitFailClosed   bool
	RateLimitRedisPrefix  string
	MaxBodyBytes          int64
	ReadHeaderTimeout     time.Duration
	ReadTimeout           time.Duration
	WriteTimeout          time.Duration
	IdleTimeout           time.Duration
}

type AuditLogConfig struct {
	Path             string
	HMACSecret       string
	Sync             bool
	MaxMetadataBytes int
}

func GetEnv(key, fallback string) string {
	if val, ok := os.LookupEnv(key); ok {
		return val
	}
	return fallback
}

func GetEnvInt(key string, fallback int) int {
	strVal := GetEnv(key, "")
	if val, err := strconv.Atoi(strVal); err == nil {
		return val
	}
	return fallback
}

func GetEnvFloat(key string, fallback float64) float64 {
	strVal := GetEnv(key, "")
	if val, err := strconv.ParseFloat(strVal, 64); err == nil {
		return val
	}
	return fallback
}

func GetEnvDuration(key string, fallback time.Duration) time.Duration {
	strVal := GetEnv(key, "")
	if val, err := time.ParseDuration(strVal); err == nil {
		return val
	}
	return fallback
}

func GetEnvBool(key string, fallback bool) bool {
	value := strings.TrimSpace(strings.ToLower(GetEnv(key, "")))
	if value == "" {
		return fallback
	}
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return fallback
	}
	return parsed
}

func GetEnvSlice(key string, fallback []string, sep string) []string {
	val := GetEnv(key, "")
	if val == "" {
		return fallback
	}
	return strings.Split(val, sep)
}

func LoadDatabaseConfig() DatabaseConfig {
	production := strings.EqualFold(strings.TrimSpace(GetEnv("APP_ENV", "development")), "production")
	maxOpenConns := GetEnvInt("DB_MAX_OPEN_CONNS", 40)
	if maxOpenConns < 1 {
		maxOpenConns = 1
	}

	legacyMinConns := GetEnvInt("DB_MAX_IDLE_CONNS", 10)
	minConns := GetEnvInt("DB_MIN_CONNS", legacyMinConns)
	if minConns < 0 {
		minConns = 0
	}
	if minConns > maxOpenConns {
		minConns = maxOpenConns
	}

	return DatabaseConfig{
		URL:             GetEnv("DATABASE_URL", ""),
		MaxOpenConns:    maxOpenConns,
		MinConns:        minConns,
		ConnMaxLifetime: GetEnvDuration("DB_CONN_MAX_LIFETIME", 30*time.Minute),
		TLSCACertPEM:    GetEnv("DATABASE_TLS_CA_PEM", ""),
		RequireTLS:      production || GetEnvBool("DATABASE_TLS_REQUIRED", false),
	}
}

func LoadRedisConfig() RedisConfig {
	production := strings.EqualFold(strings.TrimSpace(GetEnv("APP_ENV", "development")), "production")
	return RedisConfig{
		URL:           GetEnv("REDIS_URL", "localhost:6379"),
		Password:      GetEnv("REDIS_PASSWORD", ""),
		DB:            GetEnvInt("REDIS_DB", 0),
		TLSCACertPEM:  GetEnv("REDIS_TLS_CA_PEM", ""),
		TLSServerName: strings.TrimSpace(GetEnv("REDIS_TLS_SERVER_NAME", "")),
		RequireTLS:    production || GetEnvBool("REDIS_TLS_REQUIRED", false),
	}
}

func LoadKafkaConfig() KafkaConfig {
	production := strings.EqualFold(strings.TrimSpace(GetEnv("APP_ENV", "development")), "production")
	defaultSecurityProtocol := "PLAINTEXT"
	if production {
		defaultSecurityProtocol = "SASL_SSL"
	}
	securityProtocol := strings.ToUpper(strings.TrimSpace(GetEnv("KAFKA_SECURITY_PROTOCOL", defaultSecurityProtocol)))
	if securityProtocol == "" {
		securityProtocol = defaultSecurityProtocol
	}
	return KafkaConfig{
		Brokers:                GetEnvSlice("KAFKA_BROKERS", []string{"localhost:9092"}, ","),
		GroupID:                GetEnv("KAFKA_GROUP_ID", "livento-group"),
		SecurityProtocol:       securityProtocol,
		SASLMechanism:          strings.ToUpper(strings.TrimSpace(GetEnv("KAFKA_SASL_MECHANISM", "SCRAM-SHA-512"))),
		SASLUsername:           GetEnv("KAFKA_SASL_USERNAME", ""),
		SASLPassword:           GetEnv("KAFKA_SASL_PASSWORD", ""),
		TLSCACertPEM:           GetEnv("KAFKA_TLS_CA_PEM", ""),
		TLSServerName:          strings.TrimSpace(GetEnv("KAFKA_TLS_SERVER_NAME", "")),
		AllowAutoTopicCreation: GetEnvBool("KAFKA_ALLOW_AUTO_TOPIC_CREATION", !production),
		ConsumerMaxAttempts:    GetEnvInt("KAFKA_CONSUMER_MAX_ATTEMPTS", 8),
		ConsumerInitialBackoff: GetEnvDuration("KAFKA_CONSUMER_INITIAL_BACKOFF", time.Second),
		ConsumerMaxBackoff:     GetEnvDuration("KAFKA_CONSUMER_MAX_BACKOFF", 30*time.Second),
		DeadLetterEnabled:      GetEnvBool("KAFKA_DLQ_ENABLED", true),
		DeadLetterTopicSuffix:  GetEnv("KAFKA_DLQ_TOPIC_SUFFIX", ".dlq"),
	}
}

func LoadJWTConfig() JWTConfig {
	return JWTConfig{
		RequireAccountVerification: true,
		Secret:                     GetEnv("JWT_SECRET", ""),
		Issuer:                     GetEnv("JWT_ISSUER", "livento-auth"),
		Audience:                   GetEnv("JWT_AUDIENCE", "livento-api"),
		RequireTokenType:           GetEnvBool("JWT_REQUIRE_TOKEN_TYPE", true),
		AccessTTL:                  GetEnvDuration("JWT_ACCESS_TTL", 15*time.Minute),
		RefreshTTL:                 GetEnvDuration("JWT_REFRESH_TTL", 7*24*time.Hour),
	}
}

func LoadServerConfig() ServerConfig {
	return ServerConfig{
		Port:     GetEnv("PORT", "8080"),
		LogLevel: GetEnv("LOG_LEVEL", "info"),
	}
}

func LoadHTTPServerConfig() HTTPServerConfig {
	appEnv := strings.ToLower(strings.TrimSpace(GetEnv("APP_ENV", "development")))
	defaultOrigins := []string{"http://localhost:3000", "http://localhost:5173", "http://localhost:8080"}
	if appEnv == "production" {
		defaultOrigins = nil
	}
	allowedOrigins := normalizeOrigins(GetEnvSlice("ALLOWED_ORIGINS", defaultOrigins, ","))
	allowCredentials := true
	for _, origin := range allowedOrigins {
		if origin == "*" {
			allowCredentials = false
			break
		}
	}
	rateLimitFailClosed := GetEnvBool("RATE_LIMIT_FAIL_CLOSED", appEnv == "production")
	if appEnv == "production" {
		rateLimitFailClosed = true
	}

	return HTTPServerConfig{
		AppEnv:                appEnv,
		PublicBaseURL:         GetEnv("PUBLIC_BASE_URL", "http://localhost:8080"),
		AllowedOrigins:        allowedOrigins,
		AllowCredentials:      allowCredentials,
		CSRFKey:               []byte(GetEnv("CSRF_KEY", "")),
		MetricsBearerToken:    GetEnv("METRICS_BEARER_TOKEN", ""),
		RateLimitGlobalMinute: GetEnvInt("RATE_LIMIT_GLOBAL_PER_MINUTE", 300),
		RateLimitFailClosed:   rateLimitFailClosed,
		RateLimitRedisPrefix:  strings.Trim(strings.TrimSpace(GetEnv("RATE_LIMIT_REDIS_PREFIX", "livento:ratelimit")), ":"),
		MaxBodyBytes:          int64(GetEnvInt("HTTP_MAX_BODY_BYTES", 1<<20)),
		ReadHeaderTimeout:     GetEnvDuration("HTTP_READ_HEADER_TIMEOUT", 5*time.Second),
		ReadTimeout:           GetEnvDuration("HTTP_READ_TIMEOUT", 15*time.Second),
		WriteTimeout:          GetEnvDuration("HTTP_WRITE_TIMEOUT", 30*time.Second),
		IdleTimeout:           GetEnvDuration("HTTP_IDLE_TIMEOUT", 120*time.Second),
	}
}

func normalizeOrigins(origins []string) []string {
	seen := make(map[string]struct{}, len(origins))
	normalized := make([]string, 0, len(origins))
	for _, origin := range origins {
		origin = strings.TrimSpace(origin)
		if origin == "" {
			continue
		}
		if _, exists := seen[origin]; exists {
			continue
		}
		seen[origin] = struct{}{}
		normalized = append(normalized, origin)
	}
	return normalized
}

func LoadGoogleOAuthConfig() GoogleOAuthConfig {
	return GoogleOAuthConfig{
		ClientID:     GetEnv("GOOGLE_CLIENT_ID", ""),
		ClientSecret: GetEnv("GOOGLE_CLIENT_SECRET", ""),
		RedirectURL:  GetEnv("GOOGLE_REDIRECT_URL", "http://localhost:8080/auth/google/callback"),
	}
}

func LoadSMTPConfig() SMTPConfig {
	return SMTPConfig{
		Host:     GetEnv("SMTP_HOST", "localhost"),
		Port:     GetEnvInt("SMTP_PORT", 1025),
		Username: GetEnv("SMTP_USER", ""),
		Password: GetEnv("SMTP_PASS", ""),
		Sender:   GetEnv("SMTP_SENDER", "noreply@livento.com"),
		ReplyTo:  GetEnv("SMTP_REPLY_TO", ""),
	}
}

func LoadTikTokOAuthConfig() TikTokOAuthConfig {
	return TikTokOAuthConfig{
		ClientKey:         GetEnv("TIKTOK_CLIENT_KEY", ""),
		ClientSecret:      GetEnv("TIKTOK_CLIENT_SECRET", ""),
		BaseURL:           GetEnv("TIKTOK_BASE_URL", "https://open.tiktokapis.com"),
		AuthorizationURL:  GetEnv("TIKTOK_AUTHORIZATION_URL", "https://www.tiktok.com/v2/auth/authorize/"),
		RedirectURI:       GetEnv("TIKTOK_REDIRECT_URI", ""),
		Scopes:            GetEnvSlice("TIKTOK_SCOPES", []string{"user.info.basic"}, ","),
		OAuthStateSecret:  GetEnv("TIKTOK_OAUTH_STATE_SECRET", GetEnv("JWT_SECRET", "")),
		LiveEmbedDomain:   GetEnv("TIKTOK_LIVE_EMBED_DOMAIN", ""),
		LiveEmbedApproved: GetEnv("TIKTOK_LIVE_EMBED_APPROVED", "false") == "true",
		LiveRTMPEnabled:   GetEnv("TIKTOK_LIVE_RTMP_ENABLED", "false") == "true",
	}
}

func LoadPlatformWebhookConfig() PlatformWebhookConfig {
	return PlatformWebhookConfig{
		TikTokClientSecret:         GetEnv("TIKTOK_CLIENT_SECRET", ""),
		FacebookAppSecret:          GetEnv("FACEBOOK_APP_SECRET", ""),
		FacebookWebhookVerifyToken: GetEnv("FACEBOOK_WEBHOOK_VERIFY_TOKEN", ""),
		YouTubeWebhookVerifyToken:  GetEnv("YOUTUBE_WEBHOOK_VERIFY_TOKEN", ""),
		YouTubeWebhookSecret:       GetEnv("YOUTUBE_WEBHOOK_SECRET", ""),
		TwitchEventSubSecret:       GetEnv("TWITCH_EVENTSUB_SECRET", ""),
	}
}

func LoadAuditLogConfig() AuditLogConfig {
	return AuditLogConfig{
		Path:             GetEnv("AUDIT_LOG_PATH", "var/audit/livento.audit.jsonl"),
		HMACSecret:       GetEnv("AUDIT_LOG_HMAC_SECRET", ""),
		Sync:             GetEnv("AUDIT_LOG_SYNC", "true") != "false",
		MaxMetadataBytes: GetEnvInt("AUDIT_LOG_MAX_METADATA_BYTES", 32*1024),
	}
}
