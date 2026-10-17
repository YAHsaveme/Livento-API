package domain

import (
	"context"
	"errors"
	"time"
)

const (
	PlatformTikTok     = "tiktok"
	PlatformTikTokShop = "tiktok_shop"
	PlatformFacebook   = "facebook"
	PlatformYouTube    = "youtube"
	PlatformInstagram  = "instagram"
	PlatformTwitch     = "twitch"
	PlatformShopee     = "shopee"
	PlatformLazada     = "lazada"
	PlatformZalo       = "zalo"
	PlatformX          = "x"
	PlatformLinkedIn   = "linkedin"
	PlatformKick       = "kick"
)

const (
	FacebookCommentAccessModeDevelopmentTest = "DEVELOPMENT_TEST"
	FacebookCommentAccessModeProduction      = "PRODUCTION"
)

const (
	ConnectionStatusActive       = "active"
	ConnectionStatusDisconnected = "disconnected"
	ConnectionStatusExpired      = "expired"
)

const (
	OrderStatusPending       = "PENDING"
	OrderStatusSuccess       = "SUCCESS"
	OrderStatusRefunded      = "REFUNDED"
	OrderStatusPartialRefund = "PARTIAL_REFUND"
	OrderStatusFailed        = "FAILED"
)

const (
	WebhookProcessingPending    = "pending"
	WebhookProcessingInProgress = "processing"
	WebhookProcessingProcessed  = "processed"
	WebhookProcessingFailed     = "failed"
)

var (
	ErrConnectionNotFound            = errors.New("platform connection not found")
	ErrConnectionInUse               = errors.New("platform connection is used by a live session in progress")
	ErrOrderNotFound                 = errors.New("platform trade order not found")
	ErrValidation                    = errors.New("validation error")
	ErrOAuthStateUnavailable         = errors.New("OAuth request expired, already used or unavailable; start a new connection")
	ErrTokenExpired                  = errors.New("TikTok token expired, user must re-login")
	ErrTikTokNotConfigured           = errors.New("TikTok OAuth is not configured")
	ErrWebhookDuplicate              = errors.New("webhook event already processed")
	ErrWebhookProcessing             = errors.New("webhook event is already being processed")
	ErrWebhookProcessingClaimLost    = errors.New("webhook processing claim is no longer active")
	ErrWebhookNotConfigured          = errors.New("platform webhook is not configured")
	ErrWebhookSignatureInvalid       = errors.New("webhook signature invalid")
	ErrUnsupportedPlatform           = errors.New("unsupported platform")
	ErrCredentialEncryption          = errors.New("platform credential encryption is not configured")
	ErrConnectionAmbiguous           = errors.New("multiple tenants are connected to the same platform account")
	ErrPlatformOAuthNotConfigured    = errors.New("platform OAuth is not configured")
	ErrPlatformOAuthUnavailable      = errors.New("platform OAuth adapter is unavailable")
	ErrPlatformAuthorizationRequired = errors.New("platform connection authorization is required")
)

type PlatformConnection struct {
	ID                    string                 `json:"id"`
	TenantID              string                 `json:"tenant_id"`
	Platform              string                 `json:"platform"`
	ExternalAccountID     string                 `json:"external_account_id"`
	AccountName           string                 `json:"account_name"`
	Status                string                 `json:"status"`
	TokenExpiresAt        *time.Time             `json:"token_expires_at,omitempty"`
	RefreshExpiresAt      *time.Time             `json:"refresh_expires_at,omitempty"`
	Metadata              map[string]any         `json:"metadata,omitempty"`
	FacebookCommentAccess *FacebookCommentAccess `json:"facebook_comment_access,omitempty"`
	CreatedAt             time.Time              `json:"created_at"`
	UpdatedAt             time.Time              `json:"updated_at"`
}

// FacebookCommentAccess is a server-derived snapshot for the connected Page.
// It does not contain credentials and is never accepted from client requests.
type FacebookCommentAccess struct {
	Mode                      string   `json:"mode"`
	Allowed                   bool     `json:"allowed"`
	DevelopmentEligible       bool     `json:"development_eligible"`
	ProductionApprovalPresent bool     `json:"production_approval_present"`
	RequiredPermissions       []string `json:"required_permissions"`
	MissingPermissions        []string `json:"missing_permissions,omitempty"`
	BlockedReason             string   `json:"blocked_reason,omitempty"`
}

type ConnectionProfile struct {
	ConnectionID string `json:"connection_id"`
	OpenID       string `json:"open_id"`
	UnionID      string `json:"union_id,omitempty"`
	DisplayName  string `json:"display_name"`
	AvatarURL    string `json:"avatar_url,omitempty"`
}

type TradeOrder struct {
	ID              string         `json:"id"`
	TenantID        string         `json:"tenant_id,omitempty"`
	Platform        string         `json:"platform"`
	ConnectionID    string         `json:"connection_id,omitempty"`
	InternalOrderID string         `json:"internal_order_id"`
	TradeOrderID    string         `json:"trade_order_id,omitempty"`
	Status          string         `json:"status"`
	IsSandbox       bool           `json:"is_sandbox"`
	Metadata        map[string]any `json:"metadata,omitempty"`
	FulfilledAt     *time.Time     `json:"fulfilled_at,omitempty"`
	CreatedAt       time.Time      `json:"created_at"`
	UpdatedAt       time.Time      `json:"updated_at"`
}

type ExchangeCodeRequest struct {
	Code        string `json:"code"`
	State       string `json:"state,omitempty"`
	RedirectURI string `json:"redirect_uri,omitempty"`
}

type ExchangeCodeResponse struct {
	Connection PlatformConnection `json:"connection"`
	Profile    ConnectionProfile  `json:"profile"`
}

type AuthorizationURLRequest struct {
	RedirectURI     string   `json:"redirect_uri,omitempty"`
	Scopes          []string `json:"scopes,omitempty"`
	StateNonce      string   `json:"state_nonce,omitempty"`
	DisableAutoAuth *bool    `json:"disable_auto_auth,omitempty"`
}

type AuthorizationURLResponse struct {
	AuthorizationURL string    `json:"authorization_url"`
	State            string    `json:"state"`
	RedirectURI      string    `json:"redirect_uri"`
	Scopes           []string  `json:"scopes"`
	ExpiresAt        time.Time `json:"expires_at"`
}

type PlatformAuthorizationURLResponse struct {
	Platform         string    `json:"platform"`
	AuthorizationURL string    `json:"authorization_url"`
	State            string    `json:"state"`
	RedirectURI      string    `json:"redirect_uri"`
	Scopes           []string  `json:"scopes"`
	ExpiresAt        time.Time `json:"expires_at"`
}

type PlatformExchangeCodeResponse struct {
	Platform    string               `json:"platform"`
	Connections []PlatformConnection `json:"connections"`
}

type TikTokReadinessResponse struct {
	Platform             string                     `json:"platform"`
	CanConnectAccount    bool                       `json:"can_connect_account"`
	CanReadPublicVideos  bool                       `json:"can_read_public_videos"`
	CanPublishDirectPost bool                       `json:"can_publish_direct_post"`
	CanPublishLiveRTMP   bool                       `json:"can_publish_live_rtmp"`
	OAuth                TikTokOAuthReadiness       `json:"oauth"`
	Live                 TikTokLiveReadiness        `json:"live"`
	ContentPosting       TikTokContentPostReadiness `json:"content_posting"`
	WebhookActivity      *TikTokWebhookActivity     `json:"webhook_activity,omitempty"`
	RequiredActions      []string                   `json:"required_actions,omitempty"`
}

type TikTokWebhookActivity struct {
	ReceivedCount   int64      `json:"received_count"`
	PendingCount    int64      `json:"pending_count"`
	ProcessingCount int64      `json:"processing_count"`
	FailedCount     int64      `json:"failed_count"`
	LastReceivedAt  *time.Time `json:"last_received_at,omitempty"`
	LastProcessedAt *time.Time `json:"last_processed_at,omitempty"`
}

type TikTokOAuthReadiness struct {
	Configured            bool     `json:"configured"`
	RedirectURIConfigured bool     `json:"redirect_uri_configured"`
	StateProtection       bool     `json:"state_protection"`
	Scopes                []string `json:"scopes,omitempty"`
	MissingConfig         []string `json:"missing_config,omitempty"`
}

type TikTokLiveReadiness struct {
	PublicCreateLiveAPIAvailable bool     `json:"public_create_live_api_available"`
	ManualRTMPRequired           bool     `json:"manual_rtmp_required"`
	RTMPPublishingEnabled        bool     `json:"rtmp_publishing_enabled"`
	EmbedDomain                  string   `json:"embed_domain,omitempty"`
	EmbedDomainApproved          bool     `json:"embed_domain_approved"`
	SupportedModes               []string `json:"supported_modes"`
	Notes                        []string `json:"notes,omitempty"`
}

type TikTokContentPostReadiness struct {
	EnabledByScope bool     `json:"enabled_by_scope"`
	RequiredScopes []string `json:"required_scopes"`
	GrantedScopes  []string `json:"granted_scopes,omitempty"`
}

type TikTokLiveEmbedRequest struct {
	Username    string `json:"username"`
	EmbedDomain string `json:"embed_domain,omitempty"`
	Autoplay    *bool  `json:"autoplay,omitempty"`
	Muted       *bool  `json:"muted,omitempty"`
	Controls    *bool  `json:"controls,omitempty"`
}

type TikTokLiveEmbedResponse struct {
	URL                     string `json:"url"`
	EmbedDomain             string `json:"embed_domain"`
	RequiresDomainAllowlist bool   `json:"requires_domain_allowlist"`
	DomainApproved          bool   `json:"domain_approved"`
}

type TikTokRTMPValidationRequest struct {
	StreamURL string `json:"stream_url"`
	StreamKey string `json:"stream_key"`
	RTMPURL   string `json:"rtmp_url,omitempty"`
}

type TikTokRTMPValidationResponse struct {
	RTMPURL     string `json:"-"`
	RedactedURL string `json:"redacted_url"`
	Valid       bool   `json:"valid"`
}

type TikTokCreatorInfo struct {
	CreatorAvatarURL        string   `json:"creator_avatar_url"`
	CreatorUsername         string   `json:"creator_username"`
	CreatorNickname         string   `json:"creator_nickname"`
	PrivacyLevelOptions     []string `json:"privacy_level_options"`
	CommentDisabled         bool     `json:"comment_disabled"`
	DuetDisabled            bool     `json:"duet_disabled"`
	StitchDisabled          bool     `json:"stitch_disabled"`
	MaxVideoPostDurationSec int32    `json:"max_video_post_duration_sec"`
}

type TikTokPostInfo struct {
	Title                 string `json:"title,omitempty"`
	PrivacyLevel          string `json:"privacy_level"`
	DisableDuet           *bool  `json:"disable_duet,omitempty"`
	DisableComment        *bool  `json:"disable_comment,omitempty"`
	DisableStitch         *bool  `json:"disable_stitch,omitempty"`
	VideoCoverTimestampMS int32  `json:"video_cover_timestamp_ms,omitempty"`
	BrandContentToggle    *bool  `json:"brand_content_toggle,omitempty"`
	BrandOrganicToggle    *bool  `json:"brand_organic_toggle,omitempty"`
	IsAIGC                *bool  `json:"is_aigc,omitempty"`
}

type TikTokVideoSourceInfo struct {
	Source          string `json:"source"`
	VideoURL        string `json:"video_url,omitempty"`
	VideoSize       int64  `json:"video_size,omitempty"`
	ChunkSize       int64  `json:"chunk_size,omitempty"`
	TotalChunkCount int64  `json:"total_chunk_count,omitempty"`
}

type TikTokDirectVideoPostRequest struct {
	RequestID  string                `json:"request_id,omitempty"`
	ActorID    string                `json:"-"`
	PostInfo   TikTokPostInfo        `json:"post_info"`
	SourceInfo TikTokVideoSourceInfo `json:"source_info"`
}

type TikTokDirectVideoPostResponse struct {
	RequestID string `json:"request_id"`
	PublishID string `json:"publish_id"`
	UploadURL string `json:"upload_url,omitempty"`
}

type TikTokPostStatusRequest struct {
	PublishID string `json:"publish_id"`
}

type TikTokPostStatusResponse struct {
	Status                  string   `json:"status"`
	FailReason              string   `json:"fail_reason,omitempty"`
	PubliclyAvailablePostID []string `json:"publicaly_available_post_id,omitempty"`
	UploadedBytes           int64    `json:"uploaded_bytes,omitempty"`
	DownloadedBytes         int64    `json:"downloaded_bytes,omitempty"`
}

type OrderStatusResponse struct {
	InternalOrderID string `json:"internal_order_id"`
	TradeOrderID    string `json:"trade_order_id,omitempty"`
	Status          string `json:"status"`
	IsFulfilled     bool   `json:"is_fulfilled"`
	IsSandbox       bool   `json:"is_sandbox"`
}

type WebhookEventRecord struct {
	Platform               string
	DedupeKey              string
	EventType              string
	UserOpenID             string
	TenantID               string
	PlatformConnectionID   string
	ProviderSubscriptionID string
	Payload                map[string]any
}

type WebhookEventClaim struct {
	EventID    string
	ClaimToken string
	Attempt    int
}

type WebhookReplayClaim struct {
	Event WebhookEventRecord
	Claim WebhookEventClaim
}

type WebhookEventOwnership struct {
	TenantID             string
	PlatformConnectionID string
}

type WebhookChallengeRequest struct {
	Platform    string
	Mode        string
	Challenge   string
	VerifyToken string
	Topic       string
}

type StoredConnectionTokens struct {
	ShopGrantID       string
	ShopGrantRevision string
	ShopSellerOpenID  string
	ConnectionID      string
	TenantID          string
	Platform          string
	ExternalAccountID string
	AccessToken       string
	RefreshToken      string
	AccessExpiresAt   time.Time
	RefreshExpiresAt  time.Time
	Scope             string
	Status            string
	Revision          string
}

// ConnectionTokenRefresh runs once while this connection's refresh lock is held.
// Return changed=true to encrypt and persist the modified tokens. Errors roll back.
// It must use the supplied context and must not call the repository recursively.
type ConnectionTokenRefresh func(context.Context, *StoredConnectionTokens) (changed bool, err error)

type PlatformRepository interface {
	TikTokPublicationRepository
	SaveTikTokShopAuthorization(ctx context.Context, accounts []AuthorizedShopConnection) ([]PlatformConnection, error)
	WithConnectionTokenRefresh(ctx context.Context, tenantID, connectionID string, refresh ConnectionTokenRefresh) (*StoredConnectionTokens, error)
	RegisterOAuthState(ctx context.Context, platform, tenantID, actorID, state string, expiresAt time.Time) error
	ConsumeOAuthState(ctx context.Context, platform, tenantID, actorID, state string, now time.Time) error
	UpsertConnection(ctx context.Context, conn *StoredConnectionTokens, accountName string, metadata map[string]any) (*PlatformConnection, error)
	GetConnection(ctx context.Context, tenantID, connectionID string) (*PlatformConnection, error)
	GetConnectionByExternalAccount(ctx context.Context, tenantID, platform, externalAccountID string) (*PlatformConnection, error)
	GetConnectionTokens(ctx context.Context, tenantID, connectionID string) (*StoredConnectionTokens, error)
	GetConnectionTokensByOpenID(ctx context.Context, platform, openID string) (*StoredConnectionTokens, error)
	UpdateConnectionTokens(ctx context.Context, connectionID string, tokens *StoredConnectionTokens, status string) error
	RevokeTikTokAuthorization(ctx context.Context, openID string, removedAt time.Time) error
	MarkConnectionDisconnected(ctx context.Context, tenantID, connectionID string) error
	ListConnections(ctx context.Context, tenantID, platform string) ([]*PlatformConnection, error)

	GetTikTokWebhookActivity(ctx context.Context, tenantID, connectionID string) (*TikTokWebhookActivity, error)
	ResolveWebhookEventOwnership(ctx context.Context, platform, externalAccountID string) (*WebhookEventOwnership, error)
	ClaimWebhookEvent(ctx context.Context, event WebhookEventRecord, now, leaseUntil time.Time) (*WebhookEventClaim, error)
	ClaimNextTikTokWebhook(ctx context.Context, now, leaseUntil time.Time, maxAttempts int) (*WebhookReplayClaim, error)
	BindWebhookEventOwner(ctx context.Context, claim WebhookEventClaim, owner WebhookEventOwnership) error
	MarkWebhookEventProcessed(ctx context.Context, eventID, claimToken string, processedAt time.Time) error
	MarkWebhookEventFailed(ctx context.Context, eventID, claimToken, reason string, failedAt time.Time) error

	UpdateTikTokTradeOrder(ctx context.Context, order *TradeOrder, status string, fulfilledAt *time.Time, metadata map[string]any) (*TradeOrder, error)
	CreateTradeOrder(ctx context.Context, order *TradeOrder) error
	GetTradeOrderByInternalID(ctx context.Context, platform, internalOrderID string) (*TradeOrder, error)
	GetTradeOrderByTradeOrderID(ctx context.Context, platform, tradeOrderID string) (*TradeOrder, error)
	UpdateTradeOrderStatus(ctx context.Context, platform, tradeOrderID, status string, fulfilledAt *time.Time, metadata map[string]any) (*TradeOrder, error)
	UpdateTradeOrderByInternalID(ctx context.Context, platform, internalOrderID, status string, tradeOrderID string, fulfilledAt *time.Time, metadata map[string]any) (*TradeOrder, error)
}

type TikTokUsecase interface {
	ListVideos(context.Context, string, string, string) (*TikTokVideoPage, error)
	QueryVideos(context.Context, string, string, TikTokVideoQuery) (*TikTokVideoPage, error)
	ListPublications(ctx context.Context, tenantID, connectionID, cursor string) (*TikTokPublicationPage, error)
	BuildAuthorizationURL(ctx context.Context, tenantID, actorID string, req AuthorizationURLRequest) (*AuthorizationURLResponse, error)
	ExchangeCode(ctx context.Context, tenantID, actorID string, req ExchangeCodeRequest) (*ExchangeCodeResponse, error)
	GetReadiness(ctx context.Context, tenantID, connectionID string) (*TikTokReadinessResponse, error)
	BuildLiveEmbed(ctx context.Context, tenantID string, req TikTokLiveEmbedRequest) (*TikTokLiveEmbedResponse, error)
	ValidateRTMP(ctx context.Context, tenantID string, req TikTokRTMPValidationRequest) (*TikTokRTMPValidationResponse, error)
	RefreshConnection(ctx context.Context, tenantID, connectionID string) (*PlatformConnection, error)
	RevokeConnection(ctx context.Context, tenantID, connectionID string) error
	ListConnections(ctx context.Context, tenantID string) ([]*PlatformConnection, error)
	GetConnection(ctx context.Context, tenantID, connectionID string) (*PlatformConnection, error)
	GetConnectionProfile(ctx context.Context, tenantID, connectionID string) (*ConnectionProfile, error)
	QueryCreatorInfo(ctx context.Context, tenantID, connectionID string) (*TikTokCreatorInfo, error)
	InitDirectVideoPost(ctx context.Context, tenantID, connectionID string, req TikTokDirectVideoPostRequest) (*TikTokDirectVideoPostResponse, error)
	FetchPostStatus(ctx context.Context, tenantID, connectionID string, req TikTokPostStatusRequest) (*TikTokPostStatusResponse, error)
	GetOrderStatus(ctx context.Context, tenantID, internalOrderID string) (*OrderStatusResponse, error)
	ValidateWebhook(signatureHeader string, rawBody []byte) error
	ProcessWebhook(ctx context.Context, rawBody []byte) error
}

type PlatformWebhookUsecase interface {
	VerifyChallenge(ctx context.Context, req WebhookChallengeRequest) (string, error)
	ReceiveWebhook(ctx context.Context, platform string, headers map[string][]string, rawBody []byte) error
}
