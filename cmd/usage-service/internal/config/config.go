package config

import (
	"strings"
	"time"

	"github.com/livento/livento/cmd/usage-service/internal/domain"
	pkgconfig "github.com/livento/livento/pkg/config"
)

type Config struct {
	Port                   string
	KafkaEnabled           bool
	KafkaGroupID           string
	Topics                 []string
	PublishRecordedEvents  bool
	ConsumerRestartBackoff time.Duration
	ShutdownTimeout        time.Duration
	RequestLogLevel        string
	ReadHeaderTimeout      time.Duration
	ReadTimeout            time.Duration
	WriteTimeout           time.Duration
	IdleTimeout            time.Duration
	BudgetInternalSecret   string
}

func Load() Config {
	return Config{
		Port:                   pkgconfig.GetEnv("PORT", "8008"),
		KafkaEnabled:           getBool("USAGE_BILLING_CONSUMER_ENABLED", true),
		KafkaGroupID:           pkgconfig.GetEnv("USAGE_BILLING_CONSUMER_GROUP_ID", "usage-billing-consumer"),
		Topics:                 pkgconfig.GetEnvSlice("USAGE_BILLING_CONSUMER_TOPICS", domain.DefaultUsageTopics(), ","),
		PublishRecordedEvents:  getBool("USAGE_BILLING_PUBLISH_RECORDED_EVENTS", true),
		ConsumerRestartBackoff: pkgconfig.GetEnvDuration("USAGE_BILLING_CONSUMER_RESTART_BACKOFF", 2*time.Second),
		ShutdownTimeout:        pkgconfig.GetEnvDuration("USAGE_SERVICE_SHUTDOWN_TIMEOUT", 10*time.Second),
		RequestLogLevel:        pkgconfig.GetEnv("LOG_LEVEL", "info"),
		ReadHeaderTimeout:      pkgconfig.GetEnvDuration("USAGE_HTTP_READ_HEADER_TIMEOUT", 5*time.Second),
		ReadTimeout:            pkgconfig.GetEnvDuration("USAGE_HTTP_READ_TIMEOUT", 10*time.Second),
		WriteTimeout:           pkgconfig.GetEnvDuration("USAGE_HTTP_WRITE_TIMEOUT", 10*time.Second),
		IdleTimeout:            pkgconfig.GetEnvDuration("USAGE_HTTP_IDLE_TIMEOUT", 120*time.Second),
		BudgetInternalSecret:   pkgconfig.GetEnv("BUDGET_INTERNAL_SECRET", ""),
	}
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
