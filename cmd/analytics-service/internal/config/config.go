package config

import (
	"strings"
	"time"

	pkgconfig "github.com/livento/livento/pkg/config"
)

type Config struct {
	ProductUsageEnabled            bool
	ProductUsageSalt               string
	ProductUsageRetentionDays      int
	ProductUsageRateLimitPerMinute int
	Port                           string
	ClickHouseDSN                  string
	ClickHouseTLSCACertPEM         string
	ClickHouseTLSServerName        string
	ClickHouseRequireTLS           bool
	MigrationsEnabled              bool
	MigrateOnly                    bool
	KafkaEnabled                   bool
	KafkaGroupID                   string
	Topics                         []string
	ConsumerRestartBackoff         time.Duration
	RawRetentionDays               int
	FactRetentionDays              int
	QueryMaxRangeDays              int
	QueryTimeout                   time.Duration
	ShutdownTimeout                time.Duration
	LogLevel                       string
	ViewerHashSalt                 string
	WebTrafficEnabled              bool
	WebTrafficTenantID             string
	WebTrafficSiteID               string
	WebTrafficVisitorHashSalt      string
	WebTrafficAllowedOrigins       []string
	WebTrafficRateLimitPerMinute   int
	WebTrafficRateLimitFailClosed  bool
	WebTrafficMaxBodyBytes         int64
	WebTrafficCookieMaxAgeDays     int
	WebTrafficSecureCookie         bool
}

func Load() Config {
	production := strings.EqualFold(strings.TrimSpace(pkgconfig.GetEnv("APP_ENV", "development")), "production")
	httpConfig := pkgconfig.LoadHTTPServerConfig()
	webTrafficFailClosed := getBool("ANALYTICS_WEB_TRAFFIC_RATE_LIMIT_FAIL_CLOSED", production)
	if production {
		webTrafficFailClosed = true
	}
	return Config{
		ProductUsageEnabled:            getBool("ANALYTICS_PRODUCT_USAGE_ENABLED", false),
		ProductUsageSalt:               pkgconfig.GetEnv("ANALYTICS_PRODUCT_USAGE_SALT", ""),
		ProductUsageRetentionDays:      pkgconfig.GetEnvInt("ANALYTICS_PRODUCT_USAGE_RETENTION_DAYS", 90),
		ProductUsageRateLimitPerMinute: pkgconfig.GetEnvInt("ANALYTICS_PRODUCT_USAGE_RATE_LIMIT_PER_MINUTE", 60),
		Port:                           pkgconfig.GetEnv("PORT", "8009"),
		ClickHouseDSN:                  pkgconfig.GetEnv("CLICKHOUSE_DSN", "clickhouse://livento:livento_dev@localhost:9004/livento_analytics"),
		ClickHouseTLSCACertPEM:         pkgconfig.GetEnv("CLICKHOUSE_TLS_CA_PEM", ""),
		ClickHouseTLSServerName:        strings.TrimSpace(pkgconfig.GetEnv("CLICKHOUSE_TLS_SERVER_NAME", "")),
		ClickHouseRequireTLS:           production || getBool("CLICKHOUSE_TLS_REQUIRED", false),
		MigrationsEnabled:              getBool("ANALYTICS_MIGRATIONS_ENABLED", true),
		MigrateOnly:                    getBool("ANALYTICS_MIGRATE_ONLY", false),
		KafkaEnabled:                   getBool("ANALYTICS_CONSUMER_ENABLED", true),
		KafkaGroupID:                   pkgconfig.GetEnv("ANALYTICS_CONSUMER_GROUP_ID", "analytics-clickhouse-v1"),
		Topics:                         pkgconfig.GetEnvSlice("ANALYTICS_CONSUMER_TOPICS", DefaultTopics(), ","),
		ConsumerRestartBackoff:         pkgconfig.GetEnvDuration("ANALYTICS_CONSUMER_RESTART_BACKOFF", 2*time.Second),
		RawRetentionDays:               positiveInt("ANALYTICS_RAW_RETENTION_DAYS", 90),
		FactRetentionDays:              positiveInt("ANALYTICS_FACT_RETENTION_DAYS", 730),
		QueryMaxRangeDays:              positiveInt("ANALYTICS_QUERY_MAX_RANGE_DAYS", 366),
		QueryTimeout:                   pkgconfig.GetEnvDuration("ANALYTICS_QUERY_TIMEOUT", 8*time.Second),
		ShutdownTimeout:                pkgconfig.GetEnvDuration("ANALYTICS_SHUTDOWN_TIMEOUT", 15*time.Second),
		LogLevel:                       pkgconfig.GetEnv("LOG_LEVEL", "info"),
		ViewerHashSalt:                 pkgconfig.GetEnv("ANALYTICS_VIEWER_HASH_SALT", pkgconfig.GetEnv("JWT_SECRET", "livento-analytics")),
		WebTrafficEnabled:              getBool("ANALYTICS_WEB_TRAFFIC_ENABLED", false),
		WebTrafficTenantID:             strings.TrimSpace(pkgconfig.GetEnv("ANALYTICS_WEB_TRAFFIC_TENANT_ID", "")),
		WebTrafficSiteID:               strings.TrimSpace(pkgconfig.GetEnv("ANALYTICS_WEB_TRAFFIC_SITE_ID", "livento-web")),
		WebTrafficVisitorHashSalt:      pkgconfig.GetEnv("ANALYTICS_WEB_TRAFFIC_VISITOR_HASH_SALT", ""),
		WebTrafficAllowedOrigins:       pkgconfig.GetEnvSlice("ANALYTICS_WEB_TRAFFIC_ALLOWED_ORIGINS", httpConfig.AllowedOrigins, ","),
		WebTrafficRateLimitPerMinute:   positiveInt("ANALYTICS_WEB_TRAFFIC_RATE_LIMIT_PER_MINUTE", 120),
		WebTrafficRateLimitFailClosed:  webTrafficFailClosed,
		WebTrafficMaxBodyBytes:         int64(positiveInt("ANALYTICS_WEB_TRAFFIC_MAX_BODY_BYTES", 32<<10)),
		WebTrafficCookieMaxAgeDays:     positiveInt("ANALYTICS_WEB_TRAFFIC_COOKIE_MAX_AGE_DAYS", 90),
		WebTrafficSecureCookie:         production || getBool("ANALYTICS_WEB_TRAFFIC_SECURE_COOKIE", false),
	}
}

func (c Config) NormalizedTopics() []string {
	seen := make(map[string]struct{}, len(c.Topics))
	out := make([]string, 0, len(c.Topics))
	for _, topic := range c.Topics {
		topic = strings.TrimSpace(topic)
		if topic == "" {
			continue
		}
		if _, exists := seen[topic]; exists {
			continue
		}
		seen[topic] = struct{}{}
		out = append(out, topic)
	}
	return out
}

func DefaultTopics() []string {
	return []string{
		"stream.session.created", "stream.session.scheduled", "stream.session.ready",
		"stream.session.started", "stream.session.paused", "stream.session.resumed",
		"stream.session.ended", "stream.session.canceled", "stream.session.failed",
		"stream.session.emergency_stopped", "livestream.chat.message.received",
		"platform.comment.moderated", "livestream.moderation.flagged",
		"ai.response.received", "ai.response.completed", "ai.response.failed",
		"ai.generation.completed", "ai.generation.failed", "ai.usage.reported",
		"livestream.billing.usage.recorded", "platform.reply.sent",
		"platform.viewer.count.updated",
	}
}

func getBool(key string, fallback bool) bool {
	switch strings.ToLower(strings.TrimSpace(pkgconfig.GetEnv(key, ""))) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return fallback
	}
}

func positiveInt(key string, fallback int) int {
	value := pkgconfig.GetEnvInt(key, fallback)
	if value <= 0 {
		return fallback
	}
	return value
}
