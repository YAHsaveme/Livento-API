package domain

import (
	"context"
	"errors"
	"time"
)

// AIEventCostReported carries MEASURED cost quantities (tokens, characters, audio ms, seconds) of one live session.
// It is stored in session_cost_events when ingest is enabled and is deliberately NOT published to Kafka: no billing,
// credit, analytics or realtime consumer may ever see it (see topicForAIWebhookEvent).
const AIEventCostReported = "ai.cost.reported"

const (
	CostKindLLM     = "LLM"
	CostKindTTS     = "TTS"
	CostKindAvatar  = "AVATAR"
	CostKindLiveKit = "LIVEKIT"

	CostSchemaV1 = "p0.cost_evidence.v1"
)

// ErrSessionCostRejected marks an event that can never be stored: malformed, or an identity that does not match the
// session it claims. Retrying cannot help, so the receiver records it as processed and logs it.
var ErrSessionCostRejected = errors.New("session cost event rejected")

// ErrSessionCostConflict means the same semantic key (or event id) was seen with different content.
var ErrSessionCostConflict = errors.New("session cost event conflict")

type SessionCostOutcome string

const (
	SessionCostInserted  SessionCostOutcome = "inserted"
	SessionCostDuplicate SessionCostOutcome = "duplicate"
)

// SessionCostEvent is a validated ai.cost.reported event. Quantity pointers are nil when the source reported none:
// a missing quantity is never stored as zero.
type SessionCostEvent struct {
	TenantID, StreamID, RuntimeSessionID, Generation string
	EventID, CostKind, CostKey                       string
	Provider, Model, UsageSource                     string
	InputTokens, OutputTokens, Characters, AudioMS   *int64
	Seconds                                          *float64
	OccurredAt                                       time.Time
	ContentHash                                      string
}

// SessionCostStore persists one event. IngestSessionCost returns ErrSessionCostRejected (wrapped) when the full
// identity does not match, ErrSessionCostConflict (wrapped) when the key exists with other content, and
// SessionCostDuplicate for a byte-identical replay.
type SessionCostStore interface {
	IngestSessionCost(ctx context.Context, event SessionCostEvent) (SessionCostOutcome, error)
}
