package domain

import (
	"context"
	"errors"
	"time"
)

const (
	LiveAvatarModeLite                = "LITE"
	LiveAvatarTransportManagedLiveKit = "managed_livekit"
	LiveAvatarTransportLiventoLiveKit = "livento_livekit"

	LiveAvatarSessionStatusStarting = "starting"
	LiveAvatarSessionStatusActive   = "active"
	LiveAvatarSessionStatusStopping = "stopping"
	LiveAvatarSessionStatusStopped  = "stopped"
	LiveAvatarSessionStatusFailed   = "failed"

	LiveAvatarConnectionConnecting = "connecting"
	LiveAvatarConnectionConnected  = "connected"
	LiveAvatarConnectionClosing    = "closing"
	LiveAvatarConnectionClosed     = "closed"
	LiveAvatarConnectionFailed     = "failed"

	// LiveAvatarSandboxAvatarID is the only session avatar currently allowed
	// by the provider in Sandbox Mode.
	LiveAvatarSandboxAvatarID = "dd73ea75-1218-4ef3-92ce-606d5f7fbc0a"
)

var (
	ErrLiveAvatarDisabled          = errors.New("LiveAvatar integration is disabled")
	ErrLiveAvatarNotConfigured     = errors.New("LiveAvatar integration is not configured")
	ErrLiveAvatarSessionNotFound   = errors.New("LiveAvatar session not found")
	ErrLiveAvatarSessionConflict   = errors.New("LiveAvatar session idempotency conflict")
	ErrLiveAvatarInvalidTransition = errors.New("invalid LiveAvatar session transition")
	ErrLiveAvatarTransportMissing  = errors.New("LiveAvatar transport is not available on this connector instance")
	ErrLiveAvatarAudioFormat       = errors.New("LiveAvatar audio must be raw PCM 16-bit mono at 24 kHz")
)

type LiveAvatarSession struct {
	ID                string         `json:"id"`
	TenantID          string         `json:"tenant_id"`
	StreamSessionID   string         `json:"stream_session_id"`
	AIHostID          string         `json:"ai_host_id"`
	AIHostConfigID    string         `json:"ai_host_config_id"`
	ProviderSessionID string         `json:"provider_session_id,omitempty"`
	ProviderAvatarID  string         `json:"avatar_id"`
	Mode              string         `json:"mode"`
	Transport         string         `json:"transport"`
	IsSandbox         bool           `json:"is_sandbox"`
	IdempotencyKey    string         `json:"-"`
	RequestHash       string         `json:"-"`
	Status            string         `json:"status"`
	ConnectionState   string         `json:"connection_state"`
	LastEventType     string         `json:"last_event_type,omitempty"`
	LastEventAt       *time.Time     `json:"last_event_at,omitempty"`
	LastError         string         `json:"last_error,omitempty"`
	Metadata          map[string]any `json:"metadata,omitempty"`
	CreatedBy         string         `json:"created_by,omitempty"`
	StartedAt         *time.Time     `json:"started_at,omitempty"`
	StoppedAt         *time.Time     `json:"stopped_at,omitempty"`
	CreatedAt         time.Time      `json:"created_at"`
	UpdatedAt         time.Time      `json:"updated_at"`
}

type LiveAvatarSessionClaim struct {
	Session   *LiveAvatarSession
	Acquired  bool
	Duplicate bool
	Conflict  bool
}

type LiveAvatarSessionStartCompletion struct {
	ProviderSessionID string
	StartedAt         time.Time
}

type LiveAvatarSessionRepository interface {
	GetLiveAvatarStreamBinding(ctx context.Context, tenantID, streamSessionID string) (*AIRuntimeStreamBinding, error)
	ClaimLiveAvatarSession(ctx context.Context, session *LiveAvatarSession) (*LiveAvatarSessionClaim, error)
	CompleteLiveAvatarSessionStart(ctx context.Context, tenantID, sessionID string, completion LiveAvatarSessionStartCompletion) (*LiveAvatarSession, error)
	MarkLiveAvatarSessionStatus(ctx context.Context, tenantID, sessionID, status, connectionState, lastError string, occurredAt time.Time) (*LiveAvatarSession, error)
	UpdateLiveAvatarSessionEvent(ctx context.Context, tenantID, sessionID, eventType, connectionState string, occurredAt time.Time) error
	GetLiveAvatarSession(ctx context.Context, tenantID, streamSessionID string) (*LiveAvatarSession, error)
}

type StartLiveAvatarSessionRequest struct {
	AvatarID  string `json:"avatar_id,omitempty"`
	IsSandbox *bool  `json:"is_sandbox,omitempty"`
	Quality   string `json:"quality,omitempty"`
	Encoding  string `json:"encoding,omitempty"`
}

type LiveAvatarMediaToken struct {
	LiveKitURL string `json:"livekit_url"`
	Token      string `json:"token"`
	Room       string `json:"room,omitempty"`
	ExpiresIn  int    `json:"expires_in_seconds,omitempty"`
}

type StartLiveAvatarSessionResponse struct {
	Session  *LiveAvatarSession    `json:"session"`
	Media    *LiveAvatarMediaToken `json:"media,omitempty"`
	Replayed bool                  `json:"replayed"`
}

type LiveAvatarSpeakRequest struct {
	Text           string `json:"text"`
	VoiceProfileID string `json:"voice_profile_id,omitempty"`
}

type LiveAvatarChatRequest struct {
	Message        string `json:"message"`
	VoiceProfileID string `json:"voice_profile_id,omitempty"`
}

type LiveAvatarSpeechResult struct {
	Accepted bool   `json:"accepted"`
	EventID  string `json:"event_id"`
	Reply    string `json:"reply,omitempty"`
}

type LiveAvatarHealth struct {
	OK                         bool   `json:"ok"`
	Enabled                    bool   `json:"enabled"`
	Configured                 bool   `json:"configured"`
	Mode                       string `json:"mode"`
	SandboxDefault             bool   `json:"sandbox_default"`
	ProductionAvatarConfigured bool   `json:"production_avatar_configured"`
	LLMConfigured              bool   `json:"llm_configured"`
	TTSConfigured              bool   `json:"tts_configured"`
}

type LiveAvatarControlUsecase interface {
	Health(context.Context) *LiveAvatarHealth
	StartSession(ctx context.Context, tenantID, streamSessionID, actorID, idempotencyKey string, req StartLiveAvatarSessionRequest) (*StartLiveAvatarSessionResponse, error)
	GetSession(ctx context.Context, tenantID, streamSessionID string) (*LiveAvatarSession, error)
	Media(ctx context.Context, tenantID, streamSessionID string) (*LiveAvatarMediaToken, error)
	Speak(ctx context.Context, tenantID, streamSessionID string, req LiveAvatarSpeakRequest) (*LiveAvatarSpeechResult, error)
	Chat(ctx context.Context, tenantID, streamSessionID string, req LiveAvatarChatRequest) (*LiveAvatarSpeechResult, error)
	StartListening(ctx context.Context, tenantID, streamSessionID string) error
	StopListening(ctx context.Context, tenantID, streamSessionID string) error
	Interrupt(ctx context.Context, tenantID, streamSessionID string) error
	Stop(ctx context.Context, tenantID, streamSessionID string) (*LiveAvatarSession, error)
}
