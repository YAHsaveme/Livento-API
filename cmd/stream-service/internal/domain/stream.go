package domain

import (
	"context"
	"errors"
	"time"
)

const (
	PlatformTikTok = "tiktok"
)

type StreamStatus string

const (
	StatusDraft     StreamStatus = "draft"
	StatusScheduled StreamStatus = "scheduled"
	StatusPreparing StreamStatus = "preparing"
	StatusReady     StreamStatus = "ready"
	StatusLive      StreamStatus = "live"
	StatusPaused    StreamStatus = "paused"
	StatusEnding    StreamStatus = "ending"
	StatusEnded     StreamStatus = "ended"
	StatusCanceled  StreamStatus = "canceled"
	StatusFailed    StreamStatus = "failed"
)

type EmergencyStopSeverity string

type StreamCastRole string

const (
	StreamCastRolePrimary StreamCastRole = "primary"
	StreamCastRoleCohost  StreamCastRole = "cohost"
)

const (
	EmergencyStopSeverityLow      EmergencyStopSeverity = "low"
	EmergencyStopSeverityMedium   EmergencyStopSeverity = "medium"
	EmergencyStopSeverityHigh     EmergencyStopSeverity = "high"
	EmergencyStopSeverityCritical EmergencyStopSeverity = "critical"
)

const (
	EventSessionCreated          = "stream.session.created"
	EventSessionScheduled        = "stream.session.scheduled"
	EventSessionPrepareRequested = "stream.session.prepare_requested"
	EventSessionReady            = "stream.session.ready"
	EventSessionStarted          = "stream.session.started"
	EventSessionPaused           = "stream.session.paused"
	EventSessionResumed          = "stream.session.resumed"
	EventSessionStopRequested    = "stream.session.stop_requested"
	EventSessionEnded            = "stream.session.ended"
	EventSessionCanceled         = "stream.session.canceled"
	EventSessionFailed           = "stream.session.failed"
	EventSessionEmergencyStopped = "stream.session.emergency_stopped"
)

var (
	ErrSessionNotFound         = errors.New("stream session not found")
	ErrValidation              = errors.New("validation error")
	ErrInvalidStatus           = errors.New("invalid stream status")
	ErrInvalidStatusTransition = errors.New("invalid stream status transition")
	ErrEgressStopFailed        = errors.New("egress could not be stopped")
	ErrTerminalSession         = errors.New("stream session is terminal")
	ErrIdempotencyReplay       = errors.New("stream create request replayed")
	ErrIdempotencyConflict     = errors.New("stream create idempotency conflict")
	ErrPlatformBindingDenied   = errors.New("platform connection or Page binding is not permitted")
	// ErrLiveCreditInsufficient / ErrLiveCreditUnavailable come from the go-live credit gate (before anything is
	// published to the platform): not enough usable Live Credit, or the balance could not be read (fail closed).
	ErrLiveCreditInsufficient = errors.New("not enough live minutes to go live")
	ErrLiveCreditUnavailable  = errors.New("live minutes balance could not be read")
)

// LiveCreditGate is asked once, right before a Live is published, whether the tenant has enough usable credit.
type LiveCreditGate interface {
	CanGoLive(ctx context.Context, tenantID string) error
}

type StreamSession struct {
	ID                   string             `json:"id"`
	TenantID             string             `json:"tenant_id"`
	AIHostID             string             `json:"ai_host_id"`
	AIHostConfigID       string             `json:"ai_host_config_id"`
	Title                string             `json:"title"`
	Description          string             `json:"description,omitempty"`
	Platform             string             `json:"platform"`
	PlatformAccountID    string             `json:"platform_account_id"`
	PlatformConnectionID string             `json:"platform_connection_id,omitempty"`
	ExternalSessionID    string             `json:"external_session_id,omitempty"`
	Status               StreamStatus       `json:"status"`
	AutoStart            bool               `json:"auto_start"`
	Priority             int                `json:"priority"`
	ScheduledStartAt     time.Time          `json:"scheduled_start_at"`
	ScheduledEndAt       *time.Time         `json:"scheduled_end_at,omitempty"`
	ActualStartAt        *time.Time         `json:"actual_start_at,omitempty"`
	ActualEndAt          *time.Time         `json:"actual_end_at,omitempty"`
	FailureReason        string             `json:"failure_reason,omitempty"`
	CancellationReason   string             `json:"cancellation_reason,omitempty"`
	Metadata             map[string]any     `json:"metadata,omitempty"`
	Cast                 []StreamCastMember `json:"cast,omitempty"`
	CreatedBy            string             `json:"created_by"`
	UpdatedBy            string             `json:"updated_by,omitempty"`
	CreatedAt            time.Time          `json:"created_at"`
	UpdatedAt            time.Time          `json:"updated_at"`
	CreateIdempotencyKey string             `json:"-"`
	CreateRequestHash    string             `json:"-"`
}

// StreamCastMember is the canonical, tenant-scoped presenter assignment for a
// stream. The legacy ai_host_id fields on StreamSession remain the primary host
// projection so existing runtime integrations continue to work.
type StreamCastMember struct {
	ID              string `json:"id"`
	TenantID        string `json:"tenant_id"`
	StreamSessionID string `json:"stream_session_id"`
	AIHostID        string `json:"ai_host_id"`
	AIHostConfigID  string `json:"ai_host_config_id"`
	// AvatarCatalogID and VoiceID are the merchant's per-session choices; empty falls back to the host config.
	AvatarCatalogID string         `json:"avatar_catalog_id,omitempty"`
	VoiceID         string         `json:"voice_id,omitempty"`
	Role            StreamCastRole `json:"role"`
	Position        int            `json:"position"`
	CreatedBy       string         `json:"created_by,omitempty"`
	CreatedAt       time.Time      `json:"created_at"`
	UpdatedAt       time.Time      `json:"updated_at"`
}

type StreamCastMemberInput struct {
	AIHostID        string         `json:"ai_host_id"`
	AIHostConfigID  string         `json:"ai_host_config_id"`
	AvatarCatalogID string         `json:"avatar_catalog_id,omitempty"`
	VoiceID         string         `json:"voice_id,omitempty"`
	Role            StreamCastRole `json:"role,omitempty"`
	Position        int            `json:"position"`
}

type ReplaceSessionCastRequest struct {
	Members []StreamCastMemberInput `json:"members"`
}

type StatusEvent struct {
	ID         string         `json:"id"`
	SessionID  string         `json:"session_id"`
	TenantID   string         `json:"tenant_id"`
	FromStatus StreamStatus   `json:"from_status,omitempty"`
	ToStatus   StreamStatus   `json:"to_status"`
	Reason     string         `json:"reason,omitempty"`
	ActorID    string         `json:"actor_id,omitempty"`
	Metadata   map[string]any `json:"metadata,omitempty"`
	OccurredAt time.Time      `json:"occurred_at"`
}

type CreateSessionRequest struct {
	AIHostID             string                  `json:"ai_host_id"`
	AIHostConfigID       string                  `json:"ai_host_config_id"`
	Title                string                  `json:"title"`
	Description          string                  `json:"description,omitempty"`
	Platform             string                  `json:"platform,omitempty"`
	PlatformAccountID    string                  `json:"platform_account_id"`
	PlatformConnectionID string                  `json:"platform_connection_id,omitempty"`
	Status               StreamStatus            `json:"status,omitempty"`
	AutoStart            *bool                   `json:"auto_start,omitempty"`
	Priority             int                     `json:"priority,omitempty"`
	ScheduledStartAt     time.Time               `json:"scheduled_start_at"`
	ScheduledEndAt       *time.Time              `json:"scheduled_end_at,omitempty"`
	Metadata             map[string]any          `json:"metadata,omitempty"`
	Cast                 []StreamCastMemberInput `json:"cast,omitempty"`
	IdempotencyKey       string                  `json:"-"`
}

type UpdateSessionRequest struct {
	AIHostConfigID    *string        `json:"ai_host_config_id,omitempty"`
	Title             *string        `json:"title,omitempty"`
	Description       *string        `json:"description,omitempty"`
	PlatformAccountID *string        `json:"platform_account_id,omitempty"`
	AutoStart         *bool          `json:"auto_start,omitempty"`
	Priority          *int           `json:"priority,omitempty"`
	ScheduledStartAt  *time.Time     `json:"scheduled_start_at,omitempty"`
	ScheduledEndAt    *time.Time     `json:"scheduled_end_at,omitempty"`
	Metadata          map[string]any `json:"metadata,omitempty"`
}

// DuplicateSessionRequest creates an editable draft from a saved Studio
// project. Broadcast destinations and runtime state are intentionally not
// reusable; the project media, cast and authoring metadata are copied.
type DuplicateSessionRequest struct {
	Title          string `json:"title,omitempty"`
	IdempotencyKey string `json:"-"`
}

type ScheduleSessionRequest struct {
	ScheduledStartAt time.Time  `json:"scheduled_start_at"`
	ScheduledEndAt   *time.Time `json:"scheduled_end_at,omitempty"`
	AutoStart        *bool      `json:"auto_start,omitempty"`
	Priority         *int       `json:"priority,omitempty"`
	Reason           string     `json:"reason,omitempty"`
}

type TransitionRequest struct {
	Reason            string         `json:"reason,omitempty"`
	ExternalSessionID string         `json:"external_session_id,omitempty"`
	Metadata          map[string]any `json:"metadata,omitempty"`
}

type FailSessionRequest struct {
	Reason   string         `json:"reason"`
	Metadata map[string]any `json:"metadata,omitempty"`
}

type EmergencyStopSessionRequest struct {
	Reason         string                `json:"reason"`
	Severity       EmergencyStopSeverity `json:"severity,omitempty"`
	Source         string                `json:"source,omitempty"`
	CorrelationID  string                `json:"correlation_id,omitempty"`
	IdempotencyKey string                `json:"idempotency_key,omitempty"`
	Metadata       map[string]any        `json:"metadata,omitempty"`
}

type ListSessionsFilter struct {
	TenantID string
	Status   StreamStatus
	From     *time.Time
	To       *time.Time
	Limit    int
	Offset   int
}

type StatusPatch struct {
	ActorID            string
	Reason             string
	ExternalSessionID  string
	FailureReason      string
	CancellationReason string
	ActualStartAt      *time.Time
	ActualEndAt        *time.Time
	Metadata           map[string]any
	OccurredAt         time.Time
}

type StreamLifecycleEvent struct {
	EventType     string         `json:"event_type"`
	EventVersion  string         `json:"event_version"`
	TenantID      string         `json:"tenant_id"`
	SessionID     string         `json:"session_id"`
	CorrelationID string         `json:"correlation_id,omitempty"`
	OccurredAt    time.Time      `json:"occurred_at"`
	Payload       map[string]any `json:"payload"`
}

type StreamRepository interface {
	GetSessionReadiness(ctx context.Context, tenantID, sessionID string) (*StreamSession, RuntimeReadiness, error)
	CreateSession(ctx context.Context, session *StreamSession) error
	DuplicateSession(ctx context.Context, sourceSessionID string, session *StreamSession) error
	GetSession(ctx context.Context, tenantID, sessionID string) (*StreamSession, error)
	ListSessions(ctx context.Context, filter ListSessionsFilter) ([]*StreamSession, error)
	UpdateSession(ctx context.Context, session *StreamSession) error
	// PatchSessionStudioLayout sets (or, with a nil layout, clears) metadata.studio_layout under the session row lock and
	// leaves every other metadata key untouched, so a live edit cannot overwrite server-owned runtime state. It answers
	// ErrInvalidStatusTransition once the session no longer allows studio changes.
	PatchSessionStudioLayout(ctx context.Context, tenantID, sessionID, actorID string, layout any, at time.Time) (*StreamSession, error)
	TransitionSession(ctx context.Context, tenantID, sessionID string, allowedFrom []StreamStatus, to StreamStatus, patch StatusPatch) (*StreamSession, error)
	// TransitionWithRuntimeReadiness applies a transition only if check accepts
	// the server-owned readiness read under the same stream row lock.
	TransitionWithRuntimeReadiness(ctx context.Context, tenantID, sessionID string, to StreamStatus, patch StatusPatch, check ReadinessCheck) (*StreamSession, error)
	ClaimSessionsForPreparation(ctx context.Context, now time.Time, horizon time.Time, limit int) ([]*StreamSession, error)
	ClaimSessionsForEnding(ctx context.Context, now time.Time, limit int) ([]*StreamSession, error)
	ClaimStalePreparingSessions(ctx context.Context, now time.Time, cutoff time.Time, limit int) ([]*StreamSession, error)
	ClaimStaleReadySessions(ctx context.Context, now time.Time, cutoff time.Time, limit int) ([]*StreamSession, error)
	ClaimStaleEndingSessions(ctx context.Context, now time.Time, cutoff time.Time, limit int) ([]*StreamSession, error)
	ListSessionEvents(ctx context.Context, tenantID, sessionID string, limit int) ([]*StatusEvent, error)
	// ReplaceSessionCast returns the cast it replaced, read under the session lock, so the audit event is exact.
	ReplaceSessionCast(ctx context.Context, tenantID, sessionID, actorID string, members []StreamCastMember, occurredAt time.Time) ([]StreamCastMember, error)
	ListSessionCast(ctx context.Context, tenantID, sessionID string) ([]StreamCastMember, error)
}

// StreamEngine provides a generic interface to interact with media servers (e.g. LiveKit)
type StreamEngine interface {
	TerminateSession(ctx context.Context, tenantID, sessionID string) error
}

type StreamUsecase interface {
	GetSessionReadiness(ctx context.Context, tenantID, sessionID string) (*SessionReadiness, error)
	CreateSession(ctx context.Context, tenantID, actorID string, req CreateSessionRequest) (*StreamSession, error)
	DuplicateSession(ctx context.Context, tenantID, sourceSessionID, actorID string, req DuplicateSessionRequest) (*StreamSession, error)
	GetSession(ctx context.Context, tenantID, sessionID string) (*StreamSession, error)
	ListSessions(ctx context.Context, filter ListSessionsFilter) ([]*StreamSession, error)
	UpdateSession(ctx context.Context, tenantID, sessionID, actorID string, req UpdateSessionRequest) (*StreamSession, error)
	ScheduleSession(ctx context.Context, tenantID, sessionID, actorID string, req ScheduleSessionRequest) (*StreamSession, error)
	StartSession(ctx context.Context, tenantID, sessionID, actorID string, req TransitionRequest) (*StreamSession, error)
	MarkReady(ctx context.Context, tenantID, sessionID, actorID string, req TransitionRequest) (*StreamSession, error)
	GoLive(ctx context.Context, tenantID, sessionID, actorID string, req TransitionRequest) (*StreamSession, error)
	ConfirmRuntimeReady(ctx context.Context, tenantID, sessionID string, callback RuntimeCallback) (*StreamSession, error)
	FailFromRuntime(ctx context.Context, tenantID, sessionID string, callback RuntimeCallback) (*StreamSession, error)
	EndFromExecution(ctx context.Context, tenantID, sessionID string, callback RuntimeCallback) (*StreamSession, error)
	// ConvergeTerminal maps a durable P0 terminal record onto the business row (P0-FB-019 step 3,
	// default off: ErrBusinessConvergenceDisabled).
	ConvergeTerminal(ctx context.Context, tenantID, sessionID string, req TerminalConvergence) (*StreamSession, error)
	PauseSession(ctx context.Context, tenantID, sessionID, actorID string, req TransitionRequest) (*StreamSession, error)
	ResumeSession(ctx context.Context, tenantID, sessionID, actorID string, req TransitionRequest) (*StreamSession, error)
	RequestStopSession(ctx context.Context, tenantID, sessionID, actorID string, req TransitionRequest) (*StreamSession, error)
	CompleteSession(ctx context.Context, tenantID, sessionID, actorID string, req TransitionRequest) (*StreamSession, error)
	CancelSession(ctx context.Context, tenantID, sessionID, actorID string, req TransitionRequest) (*StreamSession, error)
	FailSession(ctx context.Context, tenantID, sessionID, actorID string, req FailSessionRequest) (*StreamSession, error)
	EmergencyStop(ctx context.Context, tenantID, sessionID, actorID string, req EmergencyStopSessionRequest) (*StreamSession, error)
	PrepareDueSessions(ctx context.Context, leadTime time.Duration, limit int) ([]*StreamSession, error)
	RequestOverdueStops(ctx context.Context, limit int) ([]*StreamSession, error)
	FailStalePreparingSessions(ctx context.Context, timeout time.Duration, limit int) ([]*StreamSession, error)
	FailStaleReadySessions(ctx context.Context, timeout time.Duration, limit int) ([]*StreamSession, error)
	FailStaleEndingSessions(ctx context.Context, timeout time.Duration, limit int) ([]*StreamSession, error)
	// ReconcileTerminalEgress retries the egress stop of terminal sessions that still carry an egress record.
	ReconcileTerminalEgress(ctx context.Context, limit int) (int, error)
	ListSessionEvents(ctx context.Context, tenantID, sessionID string, limit int) ([]*StatusEvent, error)
	ReplaceSessionCast(ctx context.Context, tenantID, sessionID, actorID string, req ReplaceSessionCastRequest) (*StreamSession, error)
	ListSessionCast(ctx context.Context, tenantID, sessionID string) ([]StreamCastMember, error)
}

type EventPublisher interface {
	PublishSessionEvent(ctx context.Context, event StreamLifecycleEvent) error
}

func (s StreamStatus) Valid() bool {
	switch s {
	case StatusDraft, StatusScheduled, StatusPreparing, StatusReady, StatusLive,
		StatusPaused, StatusEnding, StatusEnded, StatusCanceled, StatusFailed:
		return true
	default:
		return false
	}
}

func (s StreamStatus) Terminal() bool {
	return s == StatusEnded || s == StatusCanceled || s == StatusFailed
}

func (s EmergencyStopSeverity) Valid() bool {
	switch s {
	case EmergencyStopSeverityLow, EmergencyStopSeverityMedium, EmergencyStopSeverityHigh, EmergencyStopSeverityCritical:
		return true
	default:
		return false
	}
}

func (r StreamCastRole) Valid() bool {
	return r == StreamCastRolePrimary || r == StreamCastRoleCohost
}

func IsValidPlatform(platform string) bool {
	return platform == PlatformTikTok || platform == PlatformFacebook
}

func CanTransition(from, to StreamStatus) bool {
	if !from.Valid() || !to.Valid() || from == to || from.Terminal() {
		return false
	}

	allowed := map[StreamStatus][]StreamStatus{
		StatusDraft: {
			StatusScheduled,
			StatusPreparing,
			StatusCanceled,
			StatusFailed,
		},
		StatusScheduled: {
			StatusDraft,
			StatusPreparing,
			StatusCanceled,
			StatusFailed,
		},
		StatusPreparing: {
			StatusReady,
			StatusLive,
			StatusEnding,
			StatusCanceled,
			StatusFailed,
		},
		StatusReady: {
			StatusLive,
			StatusEnding,
			StatusCanceled,
			StatusFailed,
		},
		StatusLive: {
			StatusPaused,
			StatusEnding,
			StatusEnded,
			StatusFailed,
		},
		StatusPaused: {
			StatusLive,
			StatusEnding,
			StatusEnded,
			StatusFailed,
		},
		StatusEnding: {
			StatusEnded,
			StatusCanceled, // P0-FB-019 step 3 only: a pre-live cancel that went through ending
			StatusFailed,
		},
	}

	for _, candidate := range allowed[from] {
		if candidate == to {
			return true
		}
	}
	return false
}
