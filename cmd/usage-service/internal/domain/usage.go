package domain

import (
	"context"
	"errors"
	"time"
)

const (
	DefaultEventVersion = "1.0"

	TopicAIUsageReported                 = "ai.usage.reported"
	TopicLivestreamAIUsageReported       = "livestream.ai.usage.reported"
	TopicAIGenerationCompleted           = "ai.generation.completed"
	TopicLivestreamAIGenerationCompleted = "livestream.ai.generation.completed"
	TopicAIResponseCompleted             = "ai.response.completed"
	TopicLivestreamAIResponseCompleted   = "livestream.ai.response.completed"
	TopicBillingUsageRecorded            = "livestream.billing.usage.recorded"

	UsageTypeTokens                = "tokens"
	UsageTypeTTSSeconds            = "tts_seconds"
	UsageTypeTTSCharacters         = "tts_characters"
	UsageTypeRecordingSeconds      = "recording_seconds"
	UsageTypeRTCParticipantSeconds = "rtc_participant_seconds"
	UsageTypeStorageGBDays         = "storage_gb_days"
	UsageTypeGPUSeconds            = "gpu_seconds"

	UnitToken       = "token"
	UnitSecond      = "second"
	UnitCharacter   = "character"
	UnitGBDay       = "gb_day"
	UnitParticipant = "participant_second"

	UsageStatusRecorded = "recorded"
	UsageStatusSkipped  = "skipped"

	ResultStatusRecorded  = "recorded"
	ResultStatusDuplicate = "duplicate"
	ResultStatusSkipped   = "skipped"
)

var (
	ErrUsageEventInvalid  = errors.New("usage event invalid")
	ErrUsageEventSkipped  = errors.New("usage event skipped")
	ErrUsageEventConflict = errors.New("usage event conflict")
)

type UsageEvent struct {
	ID                 string
	TenantID           string
	SourceEventID      string
	EventType          string
	EventVersion       string
	RequestID          string
	CorrelationID      string
	SessionID          string
	AISessionID        string
	AIJobID            string
	Source             string
	SourcePayloadHash  string
	Status             string
	CostUSD            Money
	CostIdempotencyKey string
	Metadata           map[string]any
	OccurredAt         time.Time
	RecordedAt         time.Time
	CreatedAt          time.Time
}

type UsageLedgerEntry struct {
	ID               string
	TenantID         string
	UsageEventID     string
	SourceEventID    string
	UsageType        string
	Quantity         float64
	Unit             string
	BillableQuantity float64
	IdempotencyKey   string
	Metadata         map[string]any
	OccurredAt       time.Time
	CreatedAt        time.Time
}

type RecordUsageResult struct {
	Status          string
	TenantID        string
	UsageEventID    string
	SourceEventID   string
	EventInserted   bool
	EntriesReceived int
	EntriesInserted int
	InsertedEntries []UsageLedgerEntry
	RecordedEntries []UsageLedgerEntry
	Skipped         bool
	SkipReason      string
}

type UsageRepository interface {
	RecordUsage(ctx context.Context, event UsageEvent, entries []UsageLedgerEntry) (*RecordUsageResult, error)
}

type UsageRecordedPayload struct {
	EventID          string         `json:"event_id"`
	TenantID         string         `json:"tenant_id"`
	UsageType        string         `json:"usage_type"`
	Quantity         float64        `json:"quantity"`
	Unit             string         `json:"unit"`
	BillableQuantity float64        `json:"billable_quantity"`
	SourceEventID    string         `json:"source_event_id"`
	LedgerEntryID    string         `json:"ledger_entry_id"`
	SessionID        string         `json:"session_id,omitempty"`
	AISessionID      string         `json:"ai_session_id,omitempty"`
	AIJobID          string         `json:"ai_job_id,omitempty"`
	OccurredAt       time.Time      `json:"occurred_at"`
	Metadata         map[string]any `json:"metadata,omitempty"`
}

func DefaultUsageTopics() []string {
	return []string{
		TopicAIUsageReported,
		TopicLivestreamAIUsageReported,
		TopicAIGenerationCompleted,
		TopicLivestreamAIGenerationCompleted,
		TopicAIResponseCompleted,
		TopicLivestreamAIResponseCompleted,
	}
}

func IsSupportedUsageSourceEvent(eventType string) bool {
	switch eventType {
	case TopicAIUsageReported,
		TopicLivestreamAIUsageReported,
		TopicAIGenerationCompleted,
		TopicLivestreamAIGenerationCompleted,
		TopicAIResponseCompleted,
		TopicLivestreamAIResponseCompleted:
		return true
	default:
		return false
	}
}
