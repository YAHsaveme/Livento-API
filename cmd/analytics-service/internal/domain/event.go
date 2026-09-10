package domain

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/livento/livento/pkg/eventbus"
)

var ErrInvalidEvent = errors.New("invalid analytics event")

type KafkaMetadata struct {
	Topic     string
	Partition int
	Offset    int64
}

type RawEvent struct {
	EventID          string
	EventType        string
	EventVersion     string
	TenantID         string
	SessionID        string
	RequestID        string
	CorrelationID    string
	Source           string
	OccurredAt       time.Time
	IngestedAt       time.Time
	IngestionVersion uint64
	Payload          string
	PayloadHash      string
	Kafka            KafkaMetadata
}

type StreamEvent struct {
	RawEvent
	Status            string
	AIHostID          string
	AIHostConfigID    string
	Platform          string
	PlatformAccountID string
	ExternalSessionID string
	ActorID           string
	Reason            string
	ScheduledStartAt  *time.Time
	ActualStartAt     *time.Time
	ActualEndAt       *time.Time
}

type EngagementEvent struct {
	RawEvent
	Platform          string
	Source            string
	EngagementType    string
	MessageID         string
	PlatformMessageID string
	ViewerIDHash      string
	Language          string
	ProductIDs        []string
	LikeCount         uint64
	ShareCount        uint64
	FollowCount       uint64
	GiftValue         int64
}

type AIEvent struct {
	RawEvent
	AIJobID       string
	AISessionID   string
	ModelID       string
	Status        string
	ErrorCode     string
	LatencyMS     uint64
	InputTokens   uint64
	OutputTokens  uint64
	GPUSeconds    float64
	StorageBytes  uint64
	ArtifactCount uint32
}

type UsageEvent struct {
	RawEvent
	LedgerEntryID    string
	SourceEventID    string
	UsageType        string
	Unit             string
	Quantity         float64
	BillableQuantity float64
	CostMicros       int64
	Currency         string
	Provider         string
	ModelID          string
	AIJobID          string
	AISessionID      string
}

type ModerationEvent struct {
	RawEvent
	ModerationEventID string
	PolicyID          string
	Category          string
	Severity          string
	Action            string
	RiskScore         float64
}

type ViewerCountEvent struct {
	RawEvent
	Platform    string
	Source      string
	ViewerCount uint64
}

type AnalyticsEvent struct {
	Raw        RawEvent
	Stream     *StreamEvent
	Engagement *EngagementEvent
	AI         *AIEvent
	Usage      *UsageEvent
	Moderation *ModerationEvent
	Viewers    *ViewerCountEvent
}

type EventWriter interface {
	WriteEvent(ctx context.Context, event AnalyticsEvent) error
}

type EventIngestor interface {
	Ingest(ctx context.Context, event eventbus.Event, metadata KafkaMetadata) error
}

func MarshalPayload(payload any) ([]byte, error) {
	if payload == nil {
		return []byte("{}"), nil
	}
	return json.Marshal(payload)
}
