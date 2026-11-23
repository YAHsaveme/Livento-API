package domain

import (
	"context"
	"errors"
	"fmt"
	"time"
)

const (
	AIRuntimeSessionStatusStarting = "starting"
	AIRuntimeSessionStatusActive   = "active"
	AIRuntimeSessionStatusStopping = "stopping"
	AIRuntimeSessionStatusStopped  = "stopped"
	AIRuntimeSessionStatusFailed   = "failed"

	AIRuntimeAvatarStatusReady    = "ready"
	AIRuntimeAvatarStatusUpdating = "updating"
	AIRuntimeAvatarStatusDeleting = "deleting"
	AIRuntimeAvatarStatusDeleted  = "deleted"
	AIRuntimeAvatarStatusFailed   = "failed"

	// CatalogPreparationModeLegacy is set only for stream sessions which
	// predate the P0 merchant-preparation boundary. Raw catalog preparation is
	// allowed only for this server-owned classification.
	CatalogPreparationModeLegacy = "legacy"
	// CatalogPreparationModeMerchantPreparationRequired is the default for new
	// stream sessions. It requires the merchant-preparation flow rather than
	// letting raw catalog facts enter the AI runtime.
	CatalogPreparationModeMerchantPreparationRequired = "merchant_preparation_required"
)

var (
	ErrAIRuntimeSessionNotFound   = errors.New("AI runtime session not found")
	ErrAIRuntimeAvatarNotFound    = errors.New("AI runtime avatar not found")
	ErrAIRuntimeIdempotency       = errors.New("AI runtime idempotency conflict")
	ErrAIRuntimeOperationPending  = errors.New("AI runtime operation is already in progress")
	ErrAIRuntimeUnavailable       = errors.New("AI runtime is unavailable")
	ErrAIRuntimeInvalidTransition = errors.New("invalid AI runtime session transition")
	// ErrEntitlementExhausted: autonomous start refused, no Live Credit entitlement
	// (P0-FB-018). The session stays READY and nothing is charged.
	ErrEntitlementExhausted = errors.New("entitlement_exhausted: no live minutes available to start")
	// ErrPrepareLimit: too many prepares today that never went live; no provider session is started.
	ErrPrepareLimit = errors.New("prepare_limit: too many prepares without going live today")
	// ErrLiveCreditUnavailable: enforcement is on and the lease could not be obtained
	// (usage-service down, capability missing): start fails closed.
	ErrLiveCreditUnavailable = errors.New("live credit lease unavailable")
	// ErrMerchantPreparationRequired marks a server-classified P0 session:
	// raw catalog preparation is refused and readiness waits for an approved
	// merchant binding of the current execution generation.
	ErrMerchantPreparationRequired = errors.New("P0 merchant sessions require approved merchant preparation before binding")
	// ErrMerchantFactsChanged: the product list, its order, or a price/discount/claim changed after the script set was
	// created, so the approved text no longer matches the catalog. Binding it is refused; the owner re-creates the script.
	ErrMerchantFactsChanged = errors.New("merchant_facts_changed")
	// ErrNoSellableProducts: the session has no approved, on-sale product to write a script for (HTTP 422
	// NO_SELLABLE_PRODUCTS). It is also an ErrValidation.
	ErrNoSellableProducts = fmt.Errorf("%w: no sellable products in the session", ErrValidation)
)

// AIRuntimeStreamBinding is the Livento-owned source of truth used when a
// provider session is created. It prevents callers from substituting another
// tenant's host or immutable host configuration.
type AIRuntimeStreamBinding struct {
	HostName               string
	TenantID               string
	StreamSessionID        string
	CatalogPreparationMode string
	Platform               string
	ConnectedAccountID     string
	ExternalSessionID      string
	AIHostID               string
	AIHostConfigID         string
	StreamStatus           string
	ScheduledStart         time.Time
	ScheduledEnd           *time.Time
	Cast                   []AIRuntimeCastMember
}

type AIRuntimeCastMember struct {
	HostName       string `json:"host_name,omitempty"`
	AIHostID       string `json:"ai_host_id"`
	AIHostConfigID string `json:"ai_host_config_id"`
	// AvatarCatalogID and VoiceID are the per-session choices of the merchant; they win over the host config's pin.
	AvatarCatalogID string `json:"avatar_catalog_id,omitempty"`
	VoiceID         string `json:"voice_id,omitempty"`
	Role            string `json:"role"`
	Position        int    `json:"position"`
}

type AIRuntimeSession struct {
	ID                     string                   `json:"id"`
	TenantID               string                   `json:"tenant_id"`
	StreamSessionID        string                   `json:"stream_session_id"`
	AIHostID               string                   `json:"ai_host_id"`
	AIHostConfigID         string                   `json:"ai_host_config_id"`
	RuntimeAvatarMappingID string                   `json:"avatar_id,omitempty"`
	RuntimeAvatarID        string                   `json:"-"`
	RuntimeSessionID       string                   `json:"ai_session_id,omitempty"`
	IdempotencyKey         string                   `json:"-"`
	RequestHash            string                   `json:"-"`
	Status                 string                   `json:"status"`
	Mode                   string                   `json:"mode,omitempty"`
	LiveKitURL             string                   `json:"livekit_url,omitempty"`
	LastError              string                   `json:"last_error,omitempty"`
	Metadata               map[string]any           `json:"metadata,omitempty"`
	RuntimeMembers         []AIRuntimeSessionMember `json:"-"`
	CreatedBy              string                   `json:"created_by,omitempty"`
	StartedAt              *time.Time               `json:"started_at,omitempty"`
	StoppedAt              *time.Time               `json:"stopped_at,omitempty"`
	CreatedAt              time.Time                `json:"created_at"`
	UpdatedAt              time.Time                `json:"updated_at"`
}

type AIRuntimeSessionClaim struct {
	Session   *AIRuntimeSession
	Acquired  bool
	Duplicate bool
	Conflict  bool
}

type AIRuntimeSessionStartCompletion struct {
	RuntimeSessionID string
	Mode             string
	LiveKitURL       string
	MetadataPatch    map[string]any
	StartedAt        time.Time
}

// AIRuntimeSessionMember is a Livento-owned projection of one provider
// session in a multi-KOL cast. Provider credentials are deliberately excluded
// and are minted only when a browser or managed renderer needs to connect.
type AIRuntimeSessionMember struct {
	AIHostID               string `json:"ai_host_id"`
	AIHostConfigID         string `json:"ai_host_config_id"`
	RuntimeAvatarMappingID string `json:"runtime_avatar_mapping_id,omitempty"`
	RuntimeAvatarID        string `json:"runtime_avatar_id,omitempty"`
	RuntimeSessionID       string `json:"runtime_session_id"`
	Role                   string `json:"role"`
	Position               int    `json:"position"`
	Mode                   string `json:"mode,omitempty"`
	LiveKitURL             string `json:"livekit_url,omitempty"`
}

// AIRuntimeSessionGenerationMerger is the compare-and-set write for the merchant
// generation record. It stores {script_set_id, batch_id} under "merchant_generation"
// only if, in the stored row, merchant_preparation.script_set_id equals scriptSetID
// and the current generation batch id (of that set; "" when none) equals previousBatchID.
// It returns false (and writes nothing) on any mismatch or missing session.
type AIRuntimeSessionGenerationMerger interface {
	MergeMerchantGenerationIf(ctx context.Context, tenantID, streamSessionID, scriptSetID, previousBatchID, batchID string) (bool, error)
}

// A durable per-session semantic budget, independent of script-set replacements.
// The same request key reuses its reservation, including an ambiguous network retry.
type MerchantGenerationBudget interface {
	ReserveMerchantGeneration(ctx context.Context, tenantID, sessionID, setID, previousBatchID, requestKey string, limit, targetSeconds int, productIDs []string, replaceExisting bool) (bool, error)
}

// ScriptPreparationStore keeps the four script pointers of a stream session (merchant_preparation, merchant_generation,
// merchant_generation_budget, merchant_part_generation_budget) in session_script_preparation, so they no longer
// depend on an ai_runtime_sessions row. The Reserve*/MergeMerchantGenerationIf writes above operate on the same row.
// Optional like the budget interfaces above.
type ScriptPreparationStore interface {
	// GetScriptPreparation returns the stored state; found is false when the session has no row yet.
	GetScriptPreparation(ctx context.Context, tenantID, streamSessionID string) (state map[string]any, found bool, err error)
	// MergeScriptPreparation upserts: patch replaces top-level keys of the stored state, like a JSONB `||`.
	// ErrAIRuntimeSessionNotFound when the stream session does not exist for the tenant.
	MergeScriptPreparation(ctx context.Context, tenantID, streamSessionID string, patch map[string]any) error
	// AdoptLegacyScriptPreparation copies the four keys from ai_runtime_sessions.metadata of a session that predates the
	// store. It never overwrites an existing row and never touches the old metadata; adopted is false when nothing
	// was copied (row already present, or no legacy keys).
	AdoptLegacyScriptPreparation(ctx context.Context, tenantID, streamSessionID string) (adopted bool, err error)
}

var ErrMerchantGenerationLimit = errors.New("merchant_generation_limit")
var ErrMerchantPartGenerationLimit = errors.New("merchant_part_generation_limit")
var ErrMerchantPartFailureLimit = errors.New("merchant_part_failure_limit")

type AIRuntimeSessionRepository interface {
	GetStreamBinding(ctx context.Context, tenantID, streamSessionID string) (*AIRuntimeStreamBinding, error)
	ClaimRuntimeSession(ctx context.Context, session *AIRuntimeSession) (*AIRuntimeSessionClaim, error)
	CompleteRuntimeSessionStart(ctx context.Context, tenantID, streamSessionID string, completion AIRuntimeSessionStartCompletion) (*AIRuntimeSession, error)
	MarkRuntimeSessionStatus(ctx context.Context, tenantID, streamSessionID, status, lastError string, occurredAt time.Time) (*AIRuntimeSession, error)
	MergeRuntimeSessionMetadata(ctx context.Context, tenantID, streamSessionID string, patch map[string]any) (*AIRuntimeSession, error)
	GetRuntimeSession(ctx context.Context, tenantID, streamSessionID string) (*AIRuntimeSession, error)
	ListActiveRuntimeSessions(ctx context.Context, limit int) ([]*AIRuntimeSession, error)
	// ListActiveRuntimeSessionsAfter pages every active session by id (keyset, stable under
	// concurrent updates). afterID is "" for the first page.
	ListActiveRuntimeSessionsAfter(ctx context.Context, afterID string, limit int) ([]*AIRuntimeSession, error)
	ResolveAISessionID(ctx context.Context, tenantID, streamSessionID string) (string, error)
}

type AIRuntimeAvatar struct {
	ID              string     `json:"id"`
	TenantID        string     `json:"tenant_id"`
	AIHostID        string     `json:"ai_host_id"`
	AIHostConfigID  string     `json:"ai_host_config_id,omitempty"`
	RuntimeAvatarID string     `json:"-"`
	Scope           string     `json:"scope"`
	RefPhotoURL     string     `json:"ref_photo_url,omitempty"`
	Voice           string     `json:"voice,omitempty"`
	Status          string     `json:"status"`
	CreatedBy       string     `json:"created_by,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
	DeletedAt       *time.Time `json:"deleted_at,omitempty"`
}

type AIRuntimeAvatarRepository interface {
	ValidateAIHostBinding(ctx context.Context, tenantID, aiHostID, aiHostConfigID string) error
	CreateRuntimeAvatar(ctx context.Context, avatar *AIRuntimeAvatar) error
	GetRuntimeAvatar(ctx context.Context, tenantID, avatarID string) (*AIRuntimeAvatar, error)
	GetDefaultRuntimeAvatar(ctx context.Context, tenantID, aiHostID, aiHostConfigID string) (*AIRuntimeAvatar, error)
	ListRuntimeAvatars(ctx context.Context, tenantID, aiHostID string) ([]*AIRuntimeAvatar, error)
	UpdateRuntimeAvatar(ctx context.Context, avatar *AIRuntimeAvatar) error
	DeleteRuntimeAvatar(ctx context.Context, tenantID, avatarID string, deletedAt time.Time) error
}

// AvatarCatalog is a platform-owned, ready-to-use avatar (or, with OwnerTenantID, one workspace's private avatar). It is
// not tenant data; a host configuration references it. The voice is not part of it: SuggestedVoiceID is only what the
// picker preselects, the host keeps its own voice.
type AvatarCatalog struct {
	ID               string
	Slug             string
	DisplayName      string
	Gender           string
	Language         string
	ThumbnailURL     string
	Kind             string
	ProviderRef      string
	SuggestedVoiceID string
	SampleLine       string
	Tier             string
	Status           string
	SortOrder        int
	MinPlanCode      string
	OwnerTenantID    string
	// Provider and ConnectionID: a workspace's own BYOK avatar (ConnectionID empty = the platform account).
	Provider     string
	ConnectionID string
	// AvatarParams: provider-specific extra ids (tavus pal_id, anam avatar_model, runway kind); empty for most rows.
	AvatarParams map[string]string
	// Eligible is filled for the asking tenant: its active plan reaches MinPlanCode (always true without one).
	Eligible bool
	// HostVoiceID is the voice stored on the host configuration the row was resolved for (empty when none).
	HostVoiceID string
}

// AvatarCatalogPublic is the only shape a merchant client sees: no provider reference, kind, status or plan internals.
type AvatarCatalogPublic struct {
	ID               string `json:"id"`
	Slug             string `json:"slug"`
	DisplayName      string `json:"display_name"`
	Gender           string `json:"gender"`
	Language         string `json:"language"`
	ThumbnailURL     string `json:"thumbnail_url,omitempty"`
	SampleLine       string `json:"sample_line"`
	Tier             string `json:"tier"`
	SuggestedVoiceID string `json:"suggested_voice_id,omitempty"`
	Eligible         bool   `json:"eligible"`
	LockedReason     string `json:"locked_reason,omitempty"`
	// Provider and Custom are present only for a workspace's own BYOK avatar (platform avatars keep today's shape).
	Provider string `json:"provider,omitempty"`
	Custom   bool   `json:"custom,omitempty"`
}

// Public projects a catalog row for the asking tenant; a row the plan does not reach is returned locked, not hidden.
func (c *AvatarCatalog) Public() AvatarCatalogPublic {
	out := AvatarCatalogPublic{
		ID: c.ID, Slug: c.Slug, DisplayName: c.DisplayName, Gender: c.Gender, Language: c.Language,
		ThumbnailURL: c.ThumbnailURL, SampleLine: c.SampleLine, Tier: c.Tier,
		SuggestedVoiceID: c.SuggestedVoiceID, Eligible: c.Eligible,
	}
	if c.ConnectionID != "" {
		out.Provider, out.Custom = c.Provider, true
	}
	if !c.Eligible {
		out.LockedReason = "plan_required"
	}
	return out
}

type AvatarCatalogRepository interface {
	// GetAvatarCatalogForHostConfig returns the avatar a session member uses (any status: a pinned avatar that is
	// later retired keeps working) together with the voice stored on the host configuration; nil when none.
	// castAvatarCatalogID, when set, is the session's own choice and wins over the configuration's pin.
	GetAvatarCatalogForHostConfig(ctx context.Context, tenantID, aiHostConfigID, castAvatarCatalogID string) (*AvatarCatalog, error)
	// ListVisibleAvatarCatalog returns the active rows the tenant may see: platform rows and its own private rows.
	ListVisibleAvatarCatalog(ctx context.Context, tenantID string) ([]*AvatarCatalog, error)
}

type AvatarCatalogUsecase interface {
	ListVisible(ctx context.Context, tenantID string) ([]AvatarCatalogPublic, error)
}

type AIRuntimeProduct struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Description   string   `json:"description,omitempty"`
	Price         *int64   `json:"price,omitempty"`
	OriginalPrice *int64   `json:"original_price,omitempty"`
	Promotion     string   `json:"promotion,omitempty"`
	Colors        []string `json:"colors,omitempty"`
	Sizes         []string `json:"sizes,omitempty"`
	Material      string   `json:"material,omitempty"`
	Shipping      string   `json:"shipping,omitempty"`
	Warranty      string   `json:"warranty,omitempty"`
	InStock       *bool    `json:"in_stock,omitempty"`
	StockTotal    *int     `json:"stock_total,omitempty"`
	RefImage      string   `json:"ref_image,omitempty"`
	Features      []string `json:"features,omitempty"`
}

type AIRuntimeComment struct {
	Text string   `json:"text"`
	T    *float64 `json:"t,omitempty"`
}

type StartAIRuntimeSessionRequest struct {
	AvatarID          string `json:"avatar_id,omitempty"`
	IsSandbox         *bool  `json:"is_sandbox,omitempty"`
	ExecutionContract string `json:"execution_contract,omitempty"`
}

type StartAIRuntimeSessionResponse struct {
	Session            *AIRuntimeSession      `json:"session"`
	LiveKitClientToken string                 `json:"livekit_client_token,omitempty"`
	MediaSources       []AIRuntimeMediaSource `json:"media_sources,omitempty"`
	Replayed           bool                   `json:"replayed"`
}

type AIRuntimeSayRequest struct {
	Text     string `json:"text"`
	Generate bool   `json:"generate"`
}

type AIRuntimeSayResponse struct {
	OK    bool   `json:"ok"`
	Reply string `json:"reply,omitempty"`
}

type AIRuntimeChatRequest struct {
	Text   string   `json:"text"`
	Author string   `json:"author,omitempty"`
	TS     *float64 `json:"ts,omitempty"`
}

type AIRuntimeChatResponse struct {
	Accepted   bool           `json:"accepted"`
	CommentID  string         `json:"comment_id,omitempty"`
	QueueStats map[string]any `json:"queue_stats,omitempty"`
}

// AIRuntimePlatformEvent mirrors the canonical AI Runtime /events envelope.
// Livento adapters normalize every social platform into this shape before the
// provider boundary so the AI Runtime never needs platform-specific routes.
type AIRuntimePlatformEvent struct {
	EventID            string                    `json:"event_id"`
	ContractVersion    string                    `json:"contract_version,omitempty"`
	TenantID           string                    `json:"tenant_id,omitempty"`
	BusinessSessionID  string                    `json:"business_session_id,omitempty"`
	ConnectedAccountID string                    `json:"connected_account_id,omitempty"`
	ExternalSessionID  string                    `json:"external_session_id,omitempty"`
	SourceMessageID    string                    `json:"source_message_id,omitempty"`
	ModerationRef      string                    `json:"moderation_ref,omitempty"`
	Platform           string                    `json:"platform"`
	SourceStreamID     string                    `json:"source_stream_id"`
	OccurredAt         float64                   `json:"occurred_at"`
	Type               string                    `json:"type"`
	Viewer             *AIRuntimeViewerReference `json:"viewer,omitempty"`
	Payload            AIRuntimeEventPayload     `json:"payload"`
}

type AIRuntimeViewerReference struct {
	ViewerID    string `json:"viewer_id"`
	DisplayName string `json:"display_name,omitempty"`
	AvatarURL   string `json:"avatar_url,omitempty"`
}

type AIRuntimeEventPayload struct {
	Text  string `json:"text,omitempty"`
	Count *int   `json:"count,omitempty"`
}

type AIRuntimeEventsRequest struct {
	Events []AIRuntimePlatformEvent `json:"events"`
	// DeliveryOutcomesV1 opts this request into the AI Runtime's truthful
	// per-event delivery outcomes (P0-FB-013). The Runtime reads the opt-in at
	// the request root and defaults it to false, so a producer that leaves it
	// unset keeps the legacy accepted/duplicate/rejected contract verbatim.
	// Only the Facebook live-chat path sets it: its consumer retries on an
	// unresolved outcome, so it needs the truth, while the Studio paths consume
	// the legacy counters.
	DeliveryOutcomesV1 bool `json:"delivery_outcomes_v1,omitempty"`
}

type AIRuntimeEventOutcome struct {
	EventID   string `json:"event_id"`
	Status    string `json:"status"`
	CommentID string `json:"comment_id,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

type AIRuntimeEventsResponse struct {
	Events    []AIRuntimeEventOutcome `json:"events"`
	Accepted  int                     `json:"accepted"`
	Duplicate int                     `json:"duplicate"`
	Rejected  int                     `json:"rejected"`
}

type AIRuntimeIngestRequest struct {
	Comments    []AIRuntimeComment `json:"comments"`
	ViewerCount *int               `json:"viewer_count,omitempty"`
	MessageRate *float64           `json:"msg_rate,omitempty"`
}

type AIRuntimeAttachRequest struct {
	Products             []AIRuntimeProduct             `json:"products"`
	PlatformEventBinding *AIRuntimePlatformEventBinding `json:"platform_event_binding,omitempty"`
	ShopProfile          *AIRuntimeShopProfile          `json:"shop_profile,omitempty"`
	RuntimeConfig        *AIRuntimeRuntimeConfig        `json:"runtime_config,omitempty"`
}

type AIRuntimePlatformEventBinding struct {
	ContractVersion    string `json:"contract_version"`
	TenantID           string `json:"tenant_id"`
	BusinessSessionID  string `json:"business_session_id"`
	Platform           string `json:"platform"`
	ConnectedAccountID string `json:"connected_account_id"`
	ExternalSessionID  string `json:"external_session_id"`
}

type AIRuntimeShopProfile struct {
	ShopName     string `json:"shop_name,omitempty"`
	HostName     string `json:"host_name,omitempty"`
	Address      string `json:"address,omitempty"`
	Phone        string `json:"phone,omitempty"`
	SellingStyle string `json:"selling_style,omitempty"`
}

// AIRuntimeRuntimeConfig intentionally contains only fields implemented by
// the inspected AI Runtime. Pointer fields preserve partial PATCH semantics.
type AIRuntimeRuntimeConfig struct {
	CommentRate            *float64 `json:"comment_rate,omitempty"`
	MaxQAClustersPerWindow *int     `json:"max_qa_clusters_per_window,omitempty"`
	QAWindowHardTimeoutSec *float64 `json:"qa_window_hard_timeout_sec,omitempty"`
	QATopicCooldownSec     *float64 `json:"qa_topic_cooldown_sec,omitempty"`
	AnswerCacheVariants    *int     `json:"answer_cache_variants,omitempty"`
	PreparedTurnDepth      *int     `json:"prepared_turn_depth,omitempty"`
	TransientRetryCount    *int     `json:"transient_retry_count,omitempty"`
	DemandPivotEnterShare  *float64 `json:"demand_pivot_enter_share,omitempty"`
	DemandPivotExitShare   *float64 `json:"demand_pivot_exit_share,omitempty"`
	DemandPivotMinComments *int     `json:"demand_pivot_min_comments,omitempty"`
	DemandPivotScoreMargin *float64 `json:"demand_pivot_score_margin,omitempty"`
}

type AIRuntimeConfigResponse struct {
	OK             bool `json:"ok"`
	ConfigRevision int  `json:"config_revision,omitempty"`
}

type AIRuntimeScriptSetBindingRequest struct {
	ScriptSetID       string `json:"script_set_id"`
	TenantID          string `json:"tenant_id,omitempty"`
	BusinessSessionID string `json:"business_session_id,omitempty"`
}

type AIRuntimePlanRequest struct {
	Products []AIRuntimeProduct `json:"products,omitempty"`
	Persona  string             `json:"persona,omitempty"`
}

type AIRuntimeOpeningPhase struct {
	IntroShop   string `json:"intro_shop"`
	Persona     string `json:"persona"`
	PullView    string `json:"pull_view"`
	CallToShare string `json:"call_to_share"`
}

type AIRuntimeSellingPhase struct {
	ProductID        string   `json:"product_id"`
	ProductName      string   `json:"product_name"`
	KeySellingPoints []string `json:"key_selling_points"`
	MinDurationSec   int      `json:"min_duration_sec"`
	MaxDurationSec   int      `json:"max_duration_sec"`
	TransitionCue    string   `json:"transition_cue"`
}

type AIRuntimeClosingPhase struct {
	Thanks     string `json:"thanks"`
	FollowCTA  string `json:"follow_cta"`
	TeaserNext string `json:"teaser_next"`
}

type AIRuntimeRunPlan struct {
	Phases  []string                `json:"phases"`
	Opening AIRuntimeOpeningPhase   `json:"opening"`
	Selling []AIRuntimeSellingPhase `json:"selling"`
	Closing AIRuntimeClosingPhase   `json:"closing"`
	Persona string                  `json:"persona,omitempty"`
}

type AIRuntimePlanResponse struct {
	OK        bool             `json:"ok"`
	SessionID string           `json:"session_id"`
	Plan      AIRuntimeRunPlan `json:"plan"`
}

type AIRuntimeMediaToken struct {
	LiveKitURL string `json:"livekit_url"`
	Token      string `json:"token"`
	Room       string `json:"room"`
}

// AIRuntimeMediaSource is the browser-safe, short-lived connection contract
// for one real KOL media room. It contains no tenant, config or audit metadata.
type AIRuntimeMediaSource struct {
	AIHostID   string `json:"ai_host_id"`
	Role       string `json:"role"`
	Position   int    `json:"position"`
	Primary    bool   `json:"primary"`
	LiveKitURL string `json:"livekit_url"`
	Token      string `json:"token"`
}

type AIRuntimeMediaSourcesResponse struct {
	Sources []AIRuntimeMediaSource `json:"sources"`
}

type CreateAIRuntimeAvatarRequest struct {
	AIHostID       string `json:"ai_host_id"`
	AIHostConfigID string `json:"ai_host_config_id,omitempty"`
	Scope          string `json:"scope,omitempty"`
	RefPhotoURL    string `json:"ref_photo_url,omitempty"`
	Voice          string `json:"voice,omitempty"`
}

type UpdateAIRuntimeAvatarRequest struct {
	Scope       *string `json:"scope,omitempty"`
	RefPhotoURL *string `json:"ref_photo_url,omitempty"`
	Voice       *string `json:"voice,omitempty"`
}

type AIRuntimeHealth struct {
	OK              bool                  `json:"ok"`
	Status          string                `json:"status,omitempty"`
	RenderBackend   string                `json:"render_backend,omitempty"`
	StoreBackend    string                `json:"store_backend,omitempty"`
	APIKeyLoaded    *bool                 `json:"api_key_loaded,omitempty"`
	DirectorEnabled *bool                 `json:"director_enabled,omitempty"`
	LLMEngine       string                `json:"llm_engine,omitempty"`
	TTSEngine       string                `json:"tts_engine,omitempty"`
	LLMLoadError    string                `json:"llm_load_error,omitempty"`
	TTSLoadError    string                `json:"tts_load_error,omitempty"`
	Capabilities    AIRuntimeCapabilities `json:"capabilities,omitempty"`
}

type AIRuntimeCapabilities struct {
	Version   string   `json:"version"`
	Available []string `json:"available"`
}

type AIRuntimeControlUsecase interface {
	Health(ctx context.Context) (*AIRuntimeHealth, error)
	Readiness(ctx context.Context) (*AIRuntimeHealth, error)
	StartSession(ctx context.Context, tenantID, streamSessionID, actorID, idempotencyKey string, req StartAIRuntimeSessionRequest) (*StartAIRuntimeSessionResponse, error)
	GetSession(ctx context.Context, tenantID, streamSessionID string) (*AIRuntimeSession, error)
	Say(ctx context.Context, tenantID, streamSessionID string, req AIRuntimeSayRequest) (*AIRuntimeSayResponse, error)
	Interrupt(ctx context.Context, tenantID, streamSessionID string) error
	Stop(ctx context.Context, tenantID, streamSessionID string) (*AIRuntimeSession, error)
	Attach(ctx context.Context, tenantID, streamSessionID string, req AIRuntimeAttachRequest) (map[string]any, error)
	Events(ctx context.Context, tenantID, streamSessionID string, req AIRuntimeEventsRequest) (*AIRuntimeEventsResponse, error)
	ApplyConfig(ctx context.Context, tenantID, streamSessionID string, req AIRuntimeRuntimeConfig) (*AIRuntimeConfigResponse, error)
	BindScriptSet(ctx context.Context, tenantID, streamSessionID string, req AIRuntimeScriptSetBindingRequest) (map[string]any, error)
	Ingest(ctx context.Context, tenantID, streamSessionID string, req AIRuntimeIngestRequest) (map[string]any, error)
	Chat(ctx context.Context, tenantID, streamSessionID string, req AIRuntimeChatRequest) (*AIRuntimeChatResponse, error)
	CreatePlan(ctx context.Context, tenantID, streamSessionID string, req AIRuntimePlanRequest) (*AIRuntimePlanResponse, error)
	MintMediaToken(ctx context.Context, tenantID, streamSessionID string) (*AIRuntimeMediaToken, error)
	MintMediaSources(ctx context.Context, tenantID, streamSessionID string) (*AIRuntimeMediaSourcesResponse, error)
}

type AIRuntimeAvatarUsecase interface {
	CreateAvatar(ctx context.Context, tenantID, actorID string, req CreateAIRuntimeAvatarRequest) (*AIRuntimeAvatar, error)
	GetAvatar(ctx context.Context, tenantID, avatarID string) (*AIRuntimeAvatar, error)
	ListAvatars(ctx context.Context, tenantID, aiHostID string) ([]*AIRuntimeAvatar, error)
	UpdateAvatar(ctx context.Context, tenantID, avatarID string, req UpdateAIRuntimeAvatarRequest) (*AIRuntimeAvatar, error)
	DeleteAvatar(ctx context.Context, tenantID, avatarID string) error
	RegenerateIdle(ctx context.Context, tenantID, avatarID string) (map[string]any, error)
}

// PrepareLimitError carries the configured cap so the message can name it; it matches ErrPrepareLimit.
type PrepareLimitError struct{ Limit int }

func (e *PrepareLimitError) Error() string {
	return fmt.Sprintf("%s (limit %d)", ErrPrepareLimit, e.Limit)
}
func (e *PrepareLimitError) Is(target error) bool { return target == ErrPrepareLimit }
