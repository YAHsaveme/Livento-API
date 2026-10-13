package config

import (
	"strings"
	"time"

	sharedconfig "github.com/livento/livento/pkg/config"
)

type StreamConfig struct {
	SchedulerEnabled          bool
	PollInterval              time.Duration
	PreparationLead           time.Duration
	PreparationTimeout        time.Duration
	ReadyTimeout              time.Duration
	EndingTimeout             time.Duration
	BatchSize                 int
	MaxDuration               time.Duration
	StartGracePeriod          time.Duration
	ChatSimulatorEnabled      bool
	ChatSimulatorMaxBatchSize int
}

func LoadStreamConfig() StreamConfig {
	chatSimulatorDefault := "true"
	if strings.EqualFold(sharedconfig.GetEnv("APP_ENV", "development"), "production") {
		chatSimulatorDefault = "false"
	}
	return StreamConfig{
		SchedulerEnabled:          parseBool(sharedconfig.GetEnv("STREAM_SCHEDULER_ENABLED", "true")),
		PollInterval:              sharedconfig.GetEnvDuration("STREAM_SCHEDULER_POLL_INTERVAL", 15*time.Second),
		PreparationLead:           sharedconfig.GetEnvDuration("STREAM_PREPARATION_LEAD_TIME", 2*time.Minute),
		PreparationTimeout:        sharedconfig.GetEnvDuration("STREAM_PREPARATION_TIMEOUT", 10*time.Minute),
		ReadyTimeout:              sharedconfig.GetEnvDuration("STREAM_READY_TIMEOUT", 20*time.Minute),
		EndingTimeout:             sharedconfig.GetEnvDuration("STREAM_ENDING_TIMEOUT", 5*time.Minute),
		BatchSize:                 sharedconfig.GetEnvInt("STREAM_SCHEDULER_BATCH_SIZE", 25),
		MaxDuration:               sharedconfig.GetEnvDuration("STREAM_MAX_SCHEDULED_DURATION", 12*time.Hour),
		StartGracePeriod:          sharedconfig.GetEnvDuration("STREAM_START_GRACE_PERIOD", 5*time.Minute),
		ChatSimulatorEnabled:      parseBool(sharedconfig.GetEnv("CHAT_SIMULATOR_ENABLED", chatSimulatorDefault)),
		ChatSimulatorMaxBatchSize: sharedconfig.GetEnvInt("CHAT_SIMULATOR_MAX_BATCH_SIZE", 100),
	}
}

func parseBool(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "yes", "y", "on":
		return true
	default:
		return false
	}
}
