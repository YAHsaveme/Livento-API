package config

import (
	"os"
	"strings"
	"time"

	"github.com/livento/livento/cmd/realtime-gateway/internal/domain"
	pkgconfig "github.com/livento/livento/pkg/config"
)

const (
	KafkaGroupScopeShared   = "shared"
	KafkaGroupScopeInstance = "instance"
	maxKafkaGroupIDLength   = 249
)

type Config struct {
	Port                 string
	KafkaEnabled         bool
	KafkaGroupID         string
	KafkaGroupScope      string
	KafkaReadyTimeout    time.Duration
	InstanceID           string
	Topics               []string
	EventDedupeWindow    int
	SubscriberBackoff    time.Duration
	SubscriberBuffer     int
	ReplayLimit          int
	HeartbeatInterval    time.Duration
	ReconnectRetry       time.Duration
	ShutdownTimeout      time.Duration
	InternalSecret       string
	RequestLogLevel      string
	ReadHeaderTimeout    time.Duration
	ReadTimeout          time.Duration
	WriteTimeout         time.Duration
	IdleTimeout          time.Duration
	AllowedOrigins       []string
	RequireAuth          bool
	EnableInternalRoutes bool
	TenantValidationMode string
	TenantAccessSource   string
	TenantLookupTimeout  time.Duration
	AllowQueryToken      bool
	AuthCookieName       string
}

func Load() Config {
	hostname, _ := os.Hostname()

	return Config{
		Port:                 pkgconfig.GetEnv("PORT", "8007"),
		KafkaEnabled:         getBool("REALTIME_KAFKA_ENABLED", true),
		KafkaGroupID:         pkgconfig.GetEnv("REALTIME_KAFKA_GROUP_ID", "realtime-gateway"),
		KafkaGroupScope:      pkgconfig.GetEnv("REALTIME_KAFKA_GROUP_SCOPE", KafkaGroupScopeShared),
		KafkaReadyTimeout:    positiveDuration(pkgconfig.GetEnvDuration("REALTIME_KAFKA_READY_TIMEOUT", 2*time.Second), 2*time.Second),
		InstanceID:           pkgconfig.GetEnv("REALTIME_INSTANCE_ID", hostname),
		Topics:               pkgconfig.GetEnvSlice("REALTIME_TOPICS", domain.DefaultTopics(), ","),
		EventDedupeWindow:    pkgconfig.GetEnvInt("REALTIME_EVENT_DEDUPE_WINDOW", 4096),
		SubscriberBackoff:    pkgconfig.GetEnvDuration("REALTIME_SUBSCRIBER_RESTART_BACKOFF", 2*time.Second),
		SubscriberBuffer:     pkgconfig.GetEnvInt("REALTIME_SUBSCRIBER_BUFFER", 256),
		ReplayLimit:          pkgconfig.GetEnvInt("REALTIME_REPLAY_LIMIT", 1000),
		HeartbeatInterval:    pkgconfig.GetEnvDuration("REALTIME_HEARTBEAT_INTERVAL", 25*time.Second),
		ReconnectRetry:       pkgconfig.GetEnvDuration("REALTIME_SSE_RETRY_INTERVAL", 5*time.Second),
		ShutdownTimeout:      pkgconfig.GetEnvDuration("REALTIME_SHUTDOWN_TIMEOUT", 10*time.Second),
		InternalSecret:       pkgconfig.GetEnv("REALTIME_INTERNAL_SECRET", ""),
		RequestLogLevel:      pkgconfig.GetEnv("LOG_LEVEL", "info"),
		ReadHeaderTimeout:    pkgconfig.GetEnvDuration("REALTIME_HTTP_READ_HEADER_TIMEOUT", 5*time.Second),
		ReadTimeout:          pkgconfig.GetEnvDuration("REALTIME_HTTP_READ_TIMEOUT", 10*time.Second),
		WriteTimeout:         pkgconfig.GetEnvDuration("REALTIME_HTTP_WRITE_TIMEOUT", 0),
		IdleTimeout:          pkgconfig.GetEnvDuration("REALTIME_HTTP_IDLE_TIMEOUT", 120*time.Second),
		AllowedOrigins:       pkgconfig.GetEnvSlice("ALLOWED_ORIGINS", []string{"*"}, ","),
		RequireAuth:          getBool("REALTIME_REQUIRE_AUTH", true),
		EnableInternalRoutes: getBool("REALTIME_INTERNAL_ROUTES_ENABLED", true),
		TenantValidationMode: pkgconfig.GetEnv("REALTIME_TENANT_VALIDATION_MODE", "strict"),
		TenantAccessSource:   pkgconfig.GetEnv("REALTIME_TENANT_ACCESS_SOURCE", "database"),
		TenantLookupTimeout:  pkgconfig.GetEnvDuration("REALTIME_TENANT_LOOKUP_TIMEOUT", 2*time.Second),
		AllowQueryToken:      getBool("REALTIME_ALLOW_QUERY_TOKEN", false),
		AuthCookieName:       pkgconfig.GetEnv("REALTIME_AUTH_COOKIE_NAME", "livento_access_token"),
	}
}

func (c Config) UsesInstanceKafkaGroup() bool {
	return strings.EqualFold(strings.TrimSpace(c.KafkaGroupScope), KafkaGroupScopeInstance)
}

func (c Config) EffectiveKafkaGroupID() string {
	base := sanitizeKafkaGroupSegment(c.KafkaGroupID)
	if base == "" {
		base = "realtime-gateway"
	}
	if !c.UsesInstanceKafkaGroup() {
		return truncateKafkaGroupID(base)
	}

	instanceID := sanitizeKafkaGroupSegment(c.InstanceID)
	if instanceID == "" {
		instanceID = "unknown-instance"
	}
	return joinKafkaGroupID(base, instanceID)
}

func sanitizeKafkaGroupSegment(value string) string {
	var normalized strings.Builder
	for _, char := range strings.TrimSpace(value) {
		switch {
		case char >= 'a' && char <= 'z':
			normalized.WriteRune(char)
		case char >= 'A' && char <= 'Z':
			normalized.WriteRune(char)
		case char >= '0' && char <= '9':
			normalized.WriteRune(char)
		case char == '-', char == '_', char == '.':
			normalized.WriteRune(char)
		default:
			normalized.WriteByte('-')
		}
	}
	return strings.Trim(normalized.String(), "-._")
}

func truncateKafkaGroupID(value string) string {
	if len(value) <= maxKafkaGroupIDLength {
		return value
	}
	return strings.TrimRight(value[:maxKafkaGroupIDLength], "-._")
}

func joinKafkaGroupID(base, instanceID string) string {
	maxInstanceLength := maxKafkaGroupIDLength / 2
	if len(instanceID) > maxInstanceLength {
		instanceID = strings.TrimRight(instanceID[:maxInstanceLength], "-._")
	}

	maxBaseLength := maxKafkaGroupIDLength - len(instanceID) - 1
	if len(base) > maxBaseLength {
		base = strings.TrimRight(base[:maxBaseLength], "-._")
	}
	if base == "" {
		base = "realtime"
	}
	return base + "-" + instanceID
}

func (c Config) NormalizedTopics() []string {
	seen := make(map[string]struct{}, len(c.Topics))
	topics := make([]string, 0, len(c.Topics))
	for _, topic := range c.Topics {
		topic = strings.TrimSpace(topic)
		if topic == "" {
			continue
		}
		if _, ok := seen[topic]; ok {
			continue
		}
		seen[topic] = struct{}{}
		topics = append(topics, topic)
	}
	return topics
}

func getBool(key string, fallback bool) bool {
	raw := strings.TrimSpace(pkgconfig.GetEnv(key, ""))
	if raw == "" {
		return fallback
	}
	switch strings.ToLower(raw) {
	case "1", "true", "yes", "y", "on":
		return true
	case "0", "false", "no", "n", "off":
		return false
	default:
		return fallback
	}
}

func positiveDuration(value, fallback time.Duration) time.Duration {
	if value <= 0 {
		return fallback
	}
	return value
}
