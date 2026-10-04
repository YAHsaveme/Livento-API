package domain

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// P0-FB-010: server-orchestrated media join for Facebook P0 sessions. The
// state below is API-owned (D5); nothing here holds a stream URL or key.

type MediaState string

const (
	MediaStatePending             MediaState = "pending"
	MediaStateAvatarWait          MediaState = "avatar_wait"
	MediaStateEgressStarting      MediaState = "egress_starting"
	MediaStateIngestCheck         MediaState = "ingest_check"
	MediaStateReadinessSubmitted  MediaState = "readiness_submitted"
	MediaStateReady               MediaState = "ready"
	MediaStatePublished           MediaState = "published"
	MediaStateBroadcastEvidenced  MediaState = "broadcast_evidenced"
	MediaStateCleaning            MediaState = "cleaning"
	MediaStateCleaned             MediaState = "cleaned"
	MediaStateFailed              MediaState = "failed"
	MediaSourceMedia                         = "media"
	MediaSourcePlatform                      = "platform"
	MediaCleanupPending                      = "pending"
	MediaCleanupDone                         = "done"
	MediaCleanupFailed                       = "failed"
	MediaFacebookPlatform                    = "facebook"
	MediaPlatformBindingBound                = "bound"
	MediaPlatformBindingPublished            = "published"
)

// Terminal reports whether the media row needs no further work.
func (s MediaState) Terminal() bool { return s == MediaStateCleaned || s == MediaStateFailed }

// Typed media errors. Those wrapping ErrInvalidStatusTransition answer 409
// through the existing transport mapping.
var (
	ErrMediaReadinessRequired   = fmt.Errorf("%w: media readiness for the current runtime generation is required", ErrInvalidStatusTransition)
	ErrMediaRecheckFailed       = fmt.Errorf("%w: media re-check failed; the Live stays unpublished", ErrInvalidStatusTransition)
	ErrMediaPublishFailed       = fmt.Errorf("%w: Facebook Live publish failed; the session stays READY", ErrInvalidStatusTransition)
	ErrServerOrchestratedEgress = errors.New("egress for this session is server-orchestrated")
	ErrMediaDeploymentMismatch  = errors.New("LIVEKIT_DEPLOYMENT_MISMATCH: runtime and stream-service use different LiveKit deployments")
	ErrMediaEvidenceRejected    = errors.New("media evidence rejected")
	ErrMediaSessionNotFound     = errors.New("p0 media session not found")
	// ErrMediaClaimStale: the save came from a claim that another worker has since replaced (or that
	// was released). The save changed nothing.
	ErrMediaClaimStale = errors.New("p0 media session claim is stale: another worker owns the row")
)

// MediaEvidenceError carries the Runtime rejection code (for example
// stale_generation, uncorrelated_media, already_live).
type MediaEvidenceError struct{ Code string }

func (e *MediaEvidenceError) Error() string { return "media evidence rejected: " + e.Code }
func (e *MediaEvidenceError) Is(target error) bool {
	return target == ErrMediaEvidenceRejected
}

type MediaIdentity struct {
	TenantID         string
	StreamSessionID  string
	RuntimeSessionID string
	Generation       string
}

type MediaCleanup struct {
	Status         string            `json:"status"`
	Attempts       int               `json:"attempts"`
	LastErrorClass string            `json:"last_error_class"`
	Refs           map[string]string `json:"refs"`
}

type P0MediaSession struct {
	ID string
	MediaIdentity
	State               MediaState
	BindingID           string
	DestinationID       string
	ExternalLiveID      string
	RoomName            string
	AvatarIdentity      string
	SourceID            string
	EgressID            string
	ReadinessID         string
	ReadinessRecordedAt *time.Time
	PublishRequestedAt  *time.Time
	LiveConfirmedAt     *time.Time
	OpeningTurnID       string
	MediaUtteranceID    string
	MediaEvidenceID     string
	FirstBroadcastAt    *time.Time
	Cleanup             MediaCleanup
	LastErrorClass      string
	// ClaimToken is set by ClaimMediaSession and required by SaveMediaSession; rows read any other
	// way carry none and cannot be saved.
	ClaimToken     string
	StateEnteredAt time.Time
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

type MediaInterval struct {
	Source    string     `json:"source"`
	Reason    string     `json:"reason"`
	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at"`
	// LastObservedAt is the time of the latest DEFINITIVE provider observation of this open interval
	// (P0-FB-020): freshness comes from it, never from when somebody read the row.
	LastObservedAt *time.Time `json:"last_observed_at"`
}

// MediaEvidence is the read-only D3 port for usage/billing (018).
type MediaEvidence struct {
	MediaEvidenceID  string
	Identity         MediaIdentity
	FirstBroadcastAt time.Time
	DestinationID    string
	EgressID         string
	Unusable         []MediaInterval
	// Last positive observation per source (F3). Nil or stale means unknown, not healthy.
	MediaLastOKAt    *time.Time
	PlatformLastOKAt *time.Time
}

// RuntimeMediaInfo is the server-owned ai_runtime_sessions projection the
// media join reads. Nothing in it comes from a client.
type RuntimeMediaInfo struct {
	RowID            string
	Status           string
	RuntimeSessionID string
	LiveKitURL       string
	Metadata         map[string]any
}

type MediaWorkItem struct {
	TenantID  string
	SessionID string
}

// MediaLiveBinding is the platform-connector view of the 009 binding. It
// never contains the stream URL or key.
type MediaLiveBinding struct {
	State             string `json:"state"`
	DestinationID     string `json:"destination_id"`
	ExternalSessionID string `json:"external_session_id"`
	ProviderStatus    string `json:"provider_status"`
	BindingID         string `json:"binding_id"`
	// UpdatedAt is the stored time the binding last changed (zero when the peer does not send it).
	UpdatedAt time.Time `json:"updated_at"`
}

type MediaLiveHealth struct {
	ProviderStatus string `json:"provider_status"`
	StreamHealth   string `json:"stream_health"`
}

// MediaOpening is the Runtime opening receipt (D4) as relayed by ai-connector.
type MediaOpening struct {
	OpeningTurnID        string     `json:"opening_turn_id"`
	MediaUtteranceID     string     `json:"media_utterance_id"`
	ApprovedEnvelopeHash string     `json:"approved_envelope_hash"`
	PlaybackStartedAt    *time.Time `json:"playback_started_at"`
}

type MediaExecutionView struct {
	Identity       MediaIdentity
	Phase          string
	RuntimeReady   bool
	FirstBroadcast bool
	ReadinessID    string
	OpeningTurnID  string
	// FirstPlayableEvidenceID is the media_evidence_id the Runtime accepted.
	FirstPlayableEvidenceID string
	Opening                 *MediaOpening
}

type RuntimeReadyEvidence struct {
	ExpectedGeneration string    `json:"expected_generation"`
	ReadinessID        string    `json:"readiness_id"`
	DestinationID      string    `json:"destination_id"`
	SourceID           string    `json:"source_id"`
	EgressID           string    `json:"egress_id"`
	MediaReady         bool      `json:"media_ready"`
	PlatformReady      bool      `json:"platform_ready"`
	OccurredAt         time.Time `json:"occurred_at"`
}

type FirstBroadcastEvidence struct {
	ExpectedGeneration string    `json:"expected_generation"`
	ReadinessID        string    `json:"readiness_id"`
	DestinationID      string    `json:"destination_id"`
	SourceID           string    `json:"source_id"`
	OpeningTurnID      string    `json:"opening_turn_id"`
	MediaUtteranceID   string    `json:"media_utterance_id"`
	MediaEvidenceID    string    `json:"media_evidence_id"`
	OccurredAt         time.Time `json:"occurred_at"`
}

// P0MediaRepository is the D5 persistence port. A worker owns a row through a
// lease, so two workers or a replayed trigger never both act on it.
type P0MediaRepository interface {
	// IsFacebookP0 reports platform facebook and a non-legacy catalog mode.
	IsFacebookP0(ctx context.Context, tenantID, sessionID string) (bool, error)
	LoadRuntimeMedia(ctx context.Context, tenantID, sessionID string) (RuntimeMediaInfo, bool, error)
	ListMediaWork(ctx context.Context, limit int) ([]MediaWorkItem, error)
	ListMediaSessions(ctx context.Context, tenantID, sessionID string) ([]*P0MediaSession, error)
	// ClaimMediaSession creates the row when absent, then takes its lease.
	// ok is false when another worker holds an unexpired lease.
	ClaimMediaSession(ctx context.Context, id MediaIdentity, now time.Time, lease time.Duration) (row *P0MediaSession, ok bool, err error)
	// SaveMediaSession persists the mutable fields and, when releaseLease, the lease. It
	// never rewrites an existing media_evidence_id.
	SaveMediaSession(ctx context.Context, row *P0MediaSession, releaseLease bool) error
	// RecordMediaEvidence stores the first-broadcast correlation once. A replay
	// returns the stored row with created=false.
	RecordMediaEvidence(ctx context.Context, id MediaIdentity, evidenceID, openingTurnID, utteranceID string, firstBroadcastAt time.Time) (row *P0MediaSession, created bool, err error)
	// OpenMediaInterval opens (or re-observes) the open interval of a source. at is when it started;
	// observedAt is the time of the DEFINITIVE reading that supports it (zero: no new observation, so a
	// repeated read of one stored fact never advances it).
	OpenMediaInterval(ctx context.Context, id MediaIdentity, source, reason string, at, observedAt time.Time) error
	CloseMediaInterval(ctx context.Context, id MediaIdentity, source string, at time.Time) error
	// MarkMediaObservedOK records a positive observation of source (never moves backwards).
	MarkMediaObservedOK(ctx context.Context, id MediaIdentity, source string, at time.Time) error
	ListMediaIntervals(ctx context.Context, id MediaIdentity) ([]MediaInterval, error)
	GetMediaEvidence(ctx context.Context, tenantID, mediaEvidenceID string) (*MediaEvidence, error)
	// MediaLastObserved returns the last positive observation time per source (P0-FB-020 read-only).
	MediaLastObserved(ctx context.Context, id MediaIdentity) (media, platform *time.Time, err error)
}

// MediaGoLiveGate is the stream usecase's seam into the media join. It exists
// only when P0_MEDIA_JOIN_ENABLED is on.
type MediaGoLiveGate interface {
	Applies(ctx context.Context, tenantID, sessionID string) (bool, error)
	// PrepareGoLive re-checks media, publishes the Live and confirms LIVE. On
	// error the Live has not been (successfully) published.
	PrepareGoLive(ctx context.Context, tenantID, sessionID string) error
	// MediaLive is a read-only check that a non-terminal, non-cleaning media row of the
	// generation is READY, PUBLISHED or BROADCAST_EVIDENCED (a cleaned row has no egress).
	MediaLive(ctx context.Context, tenantID, sessionID, generation string) bool
	// FaultCleanup runs after a publish that could not be followed by ready -> live.
	FaultCleanup(ctx context.Context, tenantID, sessionID, reason string)
}
