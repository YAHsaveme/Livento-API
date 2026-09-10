package domain

import (
	"errors"
	"strings"
	"time"
)

const (
	DefaultEventVersion = "1.0"

	TopicStreamSessionCreated          = "stream.session.created"
	TopicStreamSessionScheduled        = "stream.session.scheduled"
	TopicStreamSessionPrepareRequested = "stream.session.prepare_requested"
	TopicStreamSessionReady            = "stream.session.ready"
	TopicStreamSessionStarted          = "stream.session.started"
	TopicStreamSessionPaused           = "stream.session.paused"
	TopicStreamSessionResumed          = "stream.session.resumed"
	TopicStreamSessionStopRequested    = "stream.session.stop_requested"
	TopicStreamSessionEnded            = "stream.session.ended"
	TopicStreamSessionCanceled         = "stream.session.canceled"
	TopicStreamSessionFailed           = "stream.session.failed"
	TopicStreamSessionEmergencyStopped = "stream.session.emergency_stopped"
	TopicStreamTimelineUpdated         = "stream.timeline.updated"
	TopicStreamAssetAttached           = "stream.session.asset.attached"
	TopicStreamAssetUpdated            = "stream.session.asset.updated"
	TopicStreamAssetDetached           = "stream.session.asset.detached"
	TopicStreamAssetAutoAttachSkipped  = "stream.session.asset.auto_attach_skipped"

	TopicChatMessageReceived   = "livestream.chat.message.received"
	TopicScriptReceived        = "livestream.script.received"
	TopicAIMediaJobRequested   = "ai.media.job.requested"
	TopicPlatformModerated     = "platform.comment.moderated"
	TopicAIResponseReceived    = "ai.response.received"
	TopicAIArtifactReady       = "ai.artifact.ready"
	TopicAIFrameReady          = "ai.frame.ready"
	TopicAIGenerationCompleted = "ai.generation.completed"
	TopicAIGenerationFailed    = "ai.generation.failed"
	TopicAIUsageReported       = "ai.usage.reported"
	TopicAIRuntimeControlEvent = "ai.runtime.control.event"
	TopicPlatformReplySent     = "platform.reply.sent"
)

var (
	ErrInvalidEvent        = errors.New("invalid realtime event")
	ErrInvalidSubscription = errors.New("invalid realtime subscription")
)

// Event is the canonical SSE payload sent to frontend clients.
type Event struct {
	EventID       string         `json:"event_id"`
	EventType     string         `json:"event_type"`
	EventVersion  string         `json:"event_version"`
	TenantID      string         `json:"tenant_id"`
	SessionID     string         `json:"session_id,omitempty"`
	CorrelationID string         `json:"correlation_id,omitempty"`
	OccurredAt    time.Time      `json:"occurred_at"`
	SourceTopic   string         `json:"source_topic,omitempty"`
	Sequence      uint64         `json:"sequence"`
	Payload       map[string]any `json:"payload,omitempty"`
}

type SubscriptionFilter struct {
	TenantID      string
	SessionID     string
	EventTypes    map[string]struct{}
	LastEventID   string
	Replay        bool
	IncludeTenant bool
}

func (e Event) Validate() error {
	if strings.TrimSpace(e.EventID) == "" {
		return ErrInvalidEvent
	}
	if strings.TrimSpace(e.EventType) == "" {
		return ErrInvalidEvent
	}
	if strings.TrimSpace(e.TenantID) == "" {
		return ErrInvalidEvent
	}
	return nil
}

func (f SubscriptionFilter) Validate() error {
	if strings.TrimSpace(f.TenantID) == "" {
		return ErrInvalidSubscription
	}
	return nil
}

func (f SubscriptionFilter) Allows(event Event) bool {
	if strings.TrimSpace(f.TenantID) != event.TenantID {
		return false
	}
	if f.SessionID != "" && event.SessionID != "" && f.SessionID != event.SessionID {
		return false
	}
	if f.SessionID != "" && event.SessionID == "" && !f.IncludeTenant {
		return false
	}
	if len(f.EventTypes) == 0 {
		return true
	}
	_, ok := f.EventTypes[event.EventType]
	return ok
}

func DefaultTopics() []string {
	return []string{
		TopicStreamSessionCreated,
		TopicStreamSessionScheduled,
		TopicStreamSessionPrepareRequested,
		TopicStreamSessionReady,
		TopicStreamSessionStarted,
		TopicStreamSessionPaused,
		TopicStreamSessionResumed,
		TopicStreamSessionStopRequested,
		TopicStreamSessionEnded,
		TopicStreamSessionCanceled,
		TopicStreamSessionFailed,
		TopicStreamSessionEmergencyStopped,
		TopicStreamTimelineUpdated,
		TopicStreamAssetAttached,
		TopicStreamAssetUpdated,
		TopicStreamAssetDetached,
		TopicStreamAssetAutoAttachSkipped,
		TopicChatMessageReceived,
		TopicScriptReceived,
		TopicAIMediaJobRequested,
		TopicPlatformModerated,
		TopicAIResponseReceived,
		TopicAIArtifactReady,
		TopicAIFrameReady,
		TopicAIGenerationCompleted,
		TopicAIGenerationFailed,
		TopicAIUsageReported,
		TopicAIRuntimeControlEvent,
		TopicPlatformReplySent,
	}
}

func NewEventTypeSet(values []string) map[string]struct{} {
	out := make(map[string]struct{}, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		out[value] = struct{}{}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
