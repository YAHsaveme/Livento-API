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

	// P0-FB-018 Live Credit (S1-S4). Disabled by default: nothing is read, written or routed.
	LiveCreditEnabled             bool
	MerchantOutcomesEnabled       bool // LIVENTO_MERCHANT_OUTCOMES_ENABLED (P0-FB-021): only makes a disabled Live Credit summary answer with an explicit code
	FailureSupervisorEnabled      bool // LIVENTO_FAILURE_SUPERVISOR_ENABLED (P0-FB-020); every supervisor behaviour here is inert without it
	LiveCreditInternalSecret      string
	LiveCreditBillingStartEnabled bool          // stays false until 010 media evidence is wired
	LiveCreditClosingReserveMS    int           // confirmed by Anh 2026-10-03 (H3)
	LiveCreditLeaseMS             int           // DR-CONFIG-001 default
	LiveCreditReconciliationWait  time.Duration // H4/H5 bounded wait
	LiveCreditHealthStalenessMS   int           // confirmed by Anh 2026-10-03; 0 disables UNKNOWN subtraction
	LiveCreditPollInterval        time.Duration
	LiveCreditIntakeBatch         int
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

		LiveCreditEnabled:             getBool("LIVE_CREDIT_ENABLED", false),
		MerchantOutcomesEnabled:       getBool("LIVENTO_MERCHANT_OUTCOMES_ENABLED", false),
		FailureSupervisorEnabled:      getBool("LIVENTO_FAILURE_SUPERVISOR_ENABLED", false),
		LiveCreditInternalSecret:      pkgconfig.GetEnv("LIVE_CREDIT_INTERNAL_SECRET", ""),
		LiveCreditBillingStartEnabled: getBool("LIVE_CREDIT_BILLING_START_ENABLED", false),
		LiveCreditClosingReserveMS:    pkgconfig.GetEnvInt("LIVE_CREDIT_CLOSING_RESERVE_MS", 120000),
		LiveCreditLeaseMS:             pkgconfig.GetEnvInt("LIVE_CREDIT_LEASE_MS", 60000),
		LiveCreditReconciliationWait:  pkgconfig.GetEnvDuration("LIVE_CREDIT_RECONCILIATION_WAIT", 10*time.Minute),
		LiveCreditHealthStalenessMS:   pkgconfig.GetEnvInt("LIVE_CREDIT_HEALTH_STALENESS_MS", 60000),
		LiveCreditPollInterval:        pkgconfig.GetEnvDuration("LIVE_CREDIT_POLL_INTERVAL", 10*time.Second),
		LiveCreditIntakeBatch:         pkgconfig.GetEnvInt("LIVE_CREDIT_INTAKE_BATCH", 100),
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
