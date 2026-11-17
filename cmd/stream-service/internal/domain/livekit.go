package domain

import (
	"context"
	"errors"
	"time"
)

var ErrMediaRuntimeUnavailable = errors.New("media runtime is unavailable")
var ErrAIRuntimeRoomNotFound = errors.New("AI runtime media room not found")
var ErrDirectOutputSecretsDisabled = errors.New("direct output secrets are disabled; use a backend-managed broadcast destination")
var ErrBroadcastDestinationUnavailable = errors.New("broadcast destination resolver is unavailable")
var ErrRecordingStorageUnavailable = errors.New("managed recording storage is unavailable")
var ErrEgressNotFound = errors.New("egress does not belong to this stream session")
var ErrStudioLayoutUnavailable = errors.New("managed studio output layout is unavailable")
var ErrStudioLayoutTokenInvalid = errors.New("studio output layout token is invalid or expired")

type LiveKitRoomResolver interface {
	ResolveRoomName(ctx context.Context, tenantID, streamSessionID string) (string, error)
}

type AIRuntimeMediaSourceResolver interface {
	ResolveMediaSources(ctx context.Context, tenantID, streamSessionID string) ([]StudioLayoutMediaSource, error)
}

type BroadcastDestinationResolver interface {
	ResolveBroadcastDestinationURLs(ctx context.Context, tenantID string, destinationIDs []string) ([]string, error)
}

type LiveKitParticipantRole string

const (
	LiveKitRoleViewer   LiveKitParticipantRole = "viewer"
	LiveKitRoleHost     LiveKitParticipantRole = "host"
	LiveKitRoleAIHost   LiveKitParticipantRole = "ai_host"
	LiveKitRoleOperator LiveKitParticipantRole = "operator"
	LiveKitRoleRecorder LiveKitParticipantRole = "recorder"
	LiveKitRoleAgent    LiveKitParticipantRole = "agent"
)

type LiveKitRoomRequest struct {
	RoomPreset              string            `json:"room_preset,omitempty"`
	EmptyTimeoutSeconds     uint32            `json:"empty_timeout_seconds,omitempty"`
	DepartureTimeoutSeconds uint32            `json:"departure_timeout_seconds,omitempty"`
	MaxParticipants         uint32            `json:"max_participants,omitempty"`
	Metadata                map[string]any    `json:"metadata,omitempty"`
	Tags                    map[string]string `json:"tags,omitempty"`
	MinPlayoutDelayMs       uint32            `json:"min_playout_delay_ms,omitempty"`
	MaxPlayoutDelayMs       uint32            `json:"max_playout_delay_ms,omitempty"`
	SyncStreams             bool              `json:"sync_streams,omitempty"`
	ReplayEnabled           bool              `json:"replay_enabled,omitempty"`
}

type LiveKitRoomResponse struct {
	Host             string            `json:"host"`
	RoomName         string            `json:"room_name"`
	RoomSID          string            `json:"room_sid,omitempty"`
	EmptyTimeout     uint32            `json:"empty_timeout_seconds,omitempty"`
	DepartureTimeout uint32            `json:"departure_timeout_seconds,omitempty"`
	MaxParticipants  uint32            `json:"max_participants,omitempty"`
	NumParticipants  uint32            `json:"num_participants,omitempty"`
	NumPublishers    uint32            `json:"num_publishers,omitempty"`
	ActiveRecording  bool              `json:"active_recording"`
	Metadata         map[string]any    `json:"metadata,omitempty"`
	Tags             map[string]string `json:"tags,omitempty"`
}

type LiveKitTokenRequest struct {
	Identity             string                 `json:"identity,omitempty"`
	Name                 string                 `json:"name,omitempty"`
	Role                 LiveKitParticipantRole `json:"role,omitempty"`
	CanPublish           *bool                  `json:"can_publish,omitempty"`
	CanSubscribe         *bool                  `json:"can_subscribe,omitempty"`
	CanPublishData       *bool                  `json:"can_publish_data,omitempty"`
	CanPublishSources    []string               `json:"can_publish_sources,omitempty"`
	CanUpdateOwnMetadata *bool                  `json:"can_update_own_metadata,omitempty"`
	CanSubscribeMetrics  *bool                  `json:"can_subscribe_metrics,omitempty"`
	RoomRecord           *bool                  `json:"room_record,omitempty"`
	IngressAdmin         *bool                  `json:"ingress_admin,omitempty"`
	Metadata             map[string]any         `json:"metadata,omitempty"`
	Attributes           map[string]string      `json:"attributes,omitempty"`
	ValidForSeconds      int64                  `json:"valid_for_seconds,omitempty"`
}

type LiveKitTokenResponse struct {
	Host      string                 `json:"host"`
	RoomName  string                 `json:"room_name"`
	Identity  string                 `json:"identity"`
	Name      string                 `json:"name,omitempty"`
	Role      LiveKitParticipantRole `json:"role"`
	Token     string                 `json:"token"`
	ExpiresAt time.Time              `json:"expires_at"`
}

type LiveKitStartEgressRequest struct {
	Layout         string                `json:"layout,omitempty"`
	CustomBaseURL  string                `json:"custom_base_url,omitempty"`
	AudioOnly      bool                  `json:"audio_only,omitempty"`
	VideoOnly      bool                  `json:"video_only,omitempty"`
	DestinationIDs []string              `json:"destination_ids,omitempty"`
	RTMPURLs       []string              `json:"rtmp_urls,omitempty"`
	StreamOutputs  []LiveKitStreamOutput `json:"stream_outputs,omitempty"`
	FileOutput     *LiveKitFileOutput    `json:"file_output,omitempty"`
	SegmentOutput  *LiveKitSegmentOutput `json:"segment_output,omitempty"`
	ImageOutput    *LiveKitImageOutput   `json:"image_output,omitempty"`
}

type LiveKitStreamOutput struct {
	Protocol string   `json:"protocol,omitempty"`
	URLs     []string `json:"urls,omitempty"`
}

type LiveKitFileOutput struct {
	FileType        string                 `json:"file_type,omitempty"`
	Filepath        string                 `json:"filepath,omitempty"`
	DisableManifest bool                   `json:"disable_manifest,omitempty"`
	Storage         *LiveKitStorageOptions `json:"storage,omitempty"`
}

type LiveKitSegmentOutput struct {
	Protocol         string                 `json:"protocol,omitempty"`
	FilenamePrefix   string                 `json:"filename_prefix,omitempty"`
	PlaylistName     string                 `json:"playlist_name,omitempty"`
	LivePlaylistName string                 `json:"live_playlist_name,omitempty"`
	SegmentDuration  uint32                 `json:"segment_duration,omitempty"`
	FilenameSuffix   string                 `json:"filename_suffix,omitempty"`
	DisableManifest  bool                   `json:"disable_manifest,omitempty"`
	Storage          *LiveKitStorageOptions `json:"storage,omitempty"`
}

type LiveKitImageOutput struct {
	CaptureInterval uint32                 `json:"capture_interval,omitempty"`
	Width           int32                  `json:"width,omitempty"`
	Height          int32                  `json:"height,omitempty"`
	FilenamePrefix  string                 `json:"filename_prefix,omitempty"`
	FilenameSuffix  string                 `json:"filename_suffix,omitempty"`
	ImageCodec      string                 `json:"image_codec,omitempty"`
	DisableManifest bool                   `json:"disable_manifest,omitempty"`
	Storage         *LiveKitStorageOptions `json:"storage,omitempty"`
}

type LiveKitStorageOptions struct {
	S3    *LiveKitS3Upload    `json:"s3,omitempty"`
	GCP   *LiveKitGCPUpload   `json:"gcp,omitempty"`
	Azure *LiveKitAzureUpload `json:"azure,omitempty"`
}

type LiveKitS3Upload struct {
	AccessKey            string            `json:"access_key,omitempty"`
	Secret               string            `json:"secret,omitempty"`
	SessionToken         string            `json:"session_token,omitempty"`
	AssumeRoleArn        string            `json:"assume_role_arn,omitempty"`
	AssumeRoleExternalID string            `json:"assume_role_external_id,omitempty"`
	Region               string            `json:"region,omitempty"`
	Endpoint             string            `json:"endpoint,omitempty"`
	Bucket               string            `json:"bucket,omitempty"`
	ForcePathStyle       bool              `json:"force_path_style,omitempty"`
	Metadata             map[string]string `json:"metadata,omitempty"`
	Tagging              string            `json:"tagging,omitempty"`
	ContentDisposition   string            `json:"content_disposition,omitempty"`
}

type LiveKitGCPUpload struct {
	Credentials string `json:"credentials,omitempty"`
	Bucket      string `json:"bucket,omitempty"`
}

type LiveKitAzureUpload struct {
	AccountName   string `json:"account_name,omitempty"`
	AccountKey    string `json:"account_key,omitempty"`
	ContainerName string `json:"container_name,omitempty"`
}

type LiveKitUpdateStreamRequest struct {
	AddDestinationIDs    []string `json:"add_destination_ids,omitempty"`
	RemoveDestinationIDs []string `json:"remove_destination_ids,omitempty"`
	AddOutputURLs        []string `json:"add_output_urls,omitempty"`
	RemoveOutputURLs     []string `json:"remove_output_urls,omitempty"`
}

type LiveKitEgressInfo struct {
	EgressID            string              `json:"egress_id"`
	RoomID              string              `json:"room_id,omitempty"`
	RoomName            string              `json:"room_name,omitempty"`
	Status              string              `json:"status"`
	StartedAt           *time.Time          `json:"started_at,omitempty"`
	EndedAt             *time.Time          `json:"ended_at,omitempty"`
	UpdatedAt           *time.Time          `json:"updated_at,omitempty"`
	StreamResults       []LiveKitStreamInfo `json:"stream_results,omitempty"`
	FileResults         []LiveKitFileInfo   `json:"file_results,omitempty"`
	ManifestLocation    string              `json:"manifest_location,omitempty"`
	Error               string              `json:"error,omitempty"`
	ErrorCode           int32               `json:"error_code,omitempty"`
	Details             string              `json:"details,omitempty"`
	RecordingArtifactID string              `json:"recording_artifact_id,omitempty"`
}

type LiveKitStreamInfo struct {
	URL       string     `json:"url,omitempty"`
	StartedAt *time.Time `json:"started_at,omitempty"`
	EndedAt   *time.Time `json:"ended_at,omitempty"`
	Status    string     `json:"status,omitempty"`
	Error     string     `json:"error,omitempty"`
}

type LiveKitFileInfo struct {
	Filename string `json:"filename,omitempty"`
	Location string `json:"location,omitempty"`
	Size     int64  `json:"size,omitempty"`
}

// StudioLayoutManifest is the deliberately small, short-lived contract read by
// Livento's managed LiveKit Egress page. Secondary source tokens are ephemeral
// capabilities returned only by this no-store route; tenant IDs, provider
// configuration IDs, storage keys and actor/audit metadata remain excluded.
type StudioLayoutManifest struct {
	StreamSessionID string                    `json:"stream_session_id"`
	Title           string                    `json:"title"`
	CanvasFormat    string                    `json:"canvas_format"`
	Cast            []StudioLayoutCastMember  `json:"cast,omitempty"`
	Assets          []StudioLayoutAsset       `json:"assets,omitempty"`
	MediaSources    []StudioLayoutMediaSource `json:"media_sources,omitempty"`
	// Chroma asks the page to remove a solid background colour from the avatar video; set only for a lone cast member
	// whose catalog avatar has a key.
	Chroma *StudioLayoutChroma `json:"chroma,omitempty"`
	// Minimal drops brand background, title and LIVE label so the picture matches the default grid; OverlayToken is
	// "" when the order-code overlay does not apply to this session.
	Minimal      bool   `json:"minimal"`
	OverlayToken string `json:"overlay_token"`
	// Layout is the owner's placement of the avatar and the order tag (session metadata studio_layout); nil when the
	// owner placed neither. Asset placement travels inside each asset's Playback.Layout.
	Layout *StudioLayout `json:"layout,omitempty"`
}

// StudioLayout is the stored and served shape of session metadata studio_layout.
type StudioLayout struct {
	Avatar   *StageObject `json:"avatar,omitempty"`
	OrderTag *StageObject `json:"order_tag,omitempty"`
}

type StudioLayoutChroma struct {
	Key string `json:"key"`
}

type StudioLayoutMediaSource struct {
	AIHostID   string         `json:"ai_host_id"`
	Role       StreamCastRole `json:"role"`
	Position   int            `json:"position"`
	Primary    bool           `json:"primary"`
	LiveKitURL string         `json:"livekit_url"`
	Token      string         `json:"token"`
}

type StudioLayoutCastMember struct {
	AIHostID string         `json:"ai_host_id"`
	Role     StreamCastRole `json:"role"`
	Position int            `json:"position"`
}

type StudioLayoutAsset struct {
	AttachmentID string           `json:"attachment_id"`
	Role         SessionAssetRole `json:"role"`
	SortOrder    int              `json:"sort_order"`
	Type         ArtifactType     `json:"type"`
	Format       string           `json:"format,omitempty"`
	DurationMS   *int             `json:"duration_ms,omitempty"`
	URL          string           `json:"url"`
	Playback     PlaybackConfig   `json:"playback"`
	DisplayName  string           `json:"display_name,omitempty"`
}

// OBSBrowserSource is a short-lived, read-only launch capability. The URL keeps
// LiveKit and manifest tokens in the fragment so reverse proxies and access logs
// do not receive them.
type OBSBrowserSource struct {
	URL          string    `json:"url"`
	ExpiresAt    time.Time `json:"expires_at"`
	Width        int       `json:"width"`
	Height       int       `json:"height"`
	FPS          int       `json:"fps"`
	RefreshAfter int       `json:"refresh_after_seconds"`
}

type LiveKitRuntimeUsecase interface {
	EnsureRoom(ctx context.Context, tenantID, sessionID, actorID string, req LiveKitRoomRequest) (*LiveKitRoomResponse, error)
	CreateToken(ctx context.Context, tenantID, sessionID, actorID string, req LiveKitTokenRequest) (*LiveKitTokenResponse, error)
	StartEgress(ctx context.Context, tenantID, sessionID, actorID string, req LiveKitStartEgressRequest) (*LiveKitEgressInfo, error)
	ListEgress(ctx context.Context, tenantID, sessionID string, activeOnly bool) ([]LiveKitEgressInfo, error)
	StopEgress(ctx context.Context, tenantID, sessionID, actorID, egressID string) (*LiveKitEgressInfo, error)
	UpdateEgressStream(ctx context.Context, tenantID, sessionID, actorID, egressID string, req LiveKitUpdateStreamRequest) (*LiveKitEgressInfo, error)
	CreateOBSBrowserSource(ctx context.Context, tenantID, sessionID, actorID string) (*OBSBrowserSource, error)
	GetStudioLayoutManifest(ctx context.Context, signedToken string) (*StudioLayoutManifest, error)
	GetStudioOverlay(ctx context.Context, signedToken string) (*StudioOverlay, error)
	ReconcilePendingRecordings(ctx context.Context, limit int) error
}

// GoLiveLocker serializes GoLive per session across replicas (P0-FB-010 F2).
type GoLiveLocker interface {
	WithGoLiveLock(ctx context.Context, tenantID, sessionID string, operation func() error) error
}

// EgressLedger is the durable record of egress started for a session (written by the egress start
// under the egress lock). It lets terminal-session cleanup skip sessions that never had an egress,
// carries the `stop_pending` marker when a stop failed, and feeds the reconciler.
type EgressLedger interface {
	// RecordEgressIntent writes the row that exists BEFORE LiveKit is called (state starting), with
	// the room the egress will be composed in.
	RecordEgressIntent(ctx context.Context, tenantID, sessionID, intentID, roomName string) error
	// ResolveEgressIntent closes the intent row once the real row (or a definite failure) is known.
	ResolveEgressIntent(ctx context.Context, tenantID, sessionID, intentID string) error
	RecordEgressStarted(ctx context.Context, tenantID, sessionID, egressID, roomName string) error
	// ActiveEgressRecords returns the session's rows that are not stopped (including intents).
	ActiveEgressRecords(ctx context.Context, tenantID, sessionID string) ([]EgressRecord, error)
	// MarkEgressStopped closes the open rows of one stored room ("" = rows without a stored room):
	// egress was seen and stopped there.
	MarkEgressStopped(ctx context.Context, tenantID, sessionID, roomName string) error
	// SettleEgressRecords handles a cleanup whose listing of roomName was empty: rows of a stored room
	// close only when the session is terminal and the row is older than settle, the rest are re-checked
	// after settle. For roomName "" (unknown room) the listing is inconclusive: rows never close, they
	// are only re-checked after settle.
	SettleEgressRecords(ctx context.Context, tenantID, sessionID, roomName string, settle time.Duration) error
	// MarkEgressStopPending records a failed stop (attempts+1, exponential backoff before the next try).
	MarkEgressStopPending(ctx context.Context, tenantID, sessionID, lastError string) error
	// ListTerminalEgressToReconcile returns terminal sessions that still carry non-stopped rows whose
	// next attempt is due, oldest due first. (`now` serves test doubles; PostgreSQL uses database time.)
	ListTerminalEgressToReconcile(ctx context.Context, now time.Time, limit int) ([]EgressCleanupItem, error)
}

// EgressRecord is an open ledger row. RoomName is empty for rows written before the room was stored.
type EgressRecord struct {
	EgressID string
	RoomName string
}

type EgressCleanupItem struct {
	TenantID  string
	SessionID string
}

// SessionEgressLocker holds the per-session egress lock (the same lock WithEgressStartLock
// takes) while fn runs. Terminal session transitions stop the session's egress under it, so an
// egress start either sees the terminal state or is seen by the stop (round-4 final review).
type SessionEgressLocker interface {
	WithEgressLock(ctx context.Context, tenantID, sessionID string, fn func() error) error
}

// LiveKitEgressStartLocker serializes the semantic "check active then start"
// operation across stream-service replicas. The PostgreSQL repository holds a
// transaction-scoped advisory lock while operation runs.
type LiveKitEgressStartLocker interface {
	WithEgressStartLock(ctx context.Context, tenantID, sessionID string, operation func() (*LiveKitEgressInfo, error)) (*LiveKitEgressInfo, error)
}

// AIRuntimeOverlayResolver reads the order-code overlay state of one session from ai-connector. Enabled is the
// session's "chot qua comment" switch; Code is "" whenever the card must be hidden.
type AIRuntimeOverlayResolver interface {
	ResolveOverlay(ctx context.Context, tenantID, streamSessionID string) (StudioOverlayState, error)
}

// AvatarChromaResolver returns the green-screen key (#RRGGBB) of a catalog avatar the tenant may use, "" when it has none.
type AvatarChromaResolver interface {
	ChromaKey(ctx context.Context, tenantID, avatarCatalogID string) (string, error)
}

type StudioOverlayState struct {
	Enabled bool
	Code    string
	Seq     int64
}

// StudioOverlay is the public, token-scoped answer polled by the egress page. It never carries a product name,
// price, person or order figure; Code is nil when the card is hidden.
type StudioOverlay struct {
	V    int     `json:"v"`
	Code *string `json:"code"`
	Seq  int64   `json:"seq"`
}
