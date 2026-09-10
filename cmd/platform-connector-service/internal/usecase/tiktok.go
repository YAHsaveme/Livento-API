package usecase

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/pkg/tiktok"
)

type Clock interface {
	Now() time.Time
}

type realClock struct{}

func (realClock) Now() time.Time {
	return time.Now().UTC()
}

type tiktokUsecase struct {
	repo    domain.PlatformRepository
	client  *tiktok.Client
	clock   Clock
	logger  *slog.Logger
	options TikTokOptions
	state   oauthStateSigner
}

type TikTokOptions struct {
	OAuthStateSecret               string
	OAuthStateTTL                  time.Duration
	LiveEmbedDomain                string
	LiveEmbedApproved              bool
	LiveRTMPEnabled                bool
	CredentialEncryptionConfigured bool
}

func NewTikTokUsecase(repo domain.PlatformRepository, client *tiktok.Client, logger *slog.Logger, clock Clock) domain.TikTokUsecase {
	return NewTikTokUsecaseWithOptions(repo, client, logger, clock, TikTokOptions{})
}

func NewTikTokUsecaseWithOptions(repo domain.PlatformRepository, client *tiktok.Client, logger *slog.Logger, clock Clock, options TikTokOptions) domain.TikTokUsecase {
	if clock == nil {
		clock = realClock{}
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &tiktokUsecase{
		repo:    repo,
		client:  client,
		clock:   clock,
		logger:  logger,
		options: options,
		state:   newOAuthStateSigner(options.OAuthStateSecret, options.OAuthStateTTL, clock),
	}
}

func (u *tiktokUsecase) BuildAuthorizationURL(ctx context.Context, tenantID, actorID string, req domain.AuthorizationURLRequest) (*domain.AuthorizationURLResponse, error) {
	_ = ctx
	if u.client == nil {
		return nil, domain.ErrTikTokNotConfigured
	}
	tenantID = strings.TrimSpace(tenantID)
	actorID = strings.TrimSpace(actorID)
	if tenantID == "" {
		return nil, fmt.Errorf("%w: tenant_id is required", domain.ErrValidation)
	}
	if actorID == "" {
		return nil, fmt.Errorf("%w: actor_id is required", domain.ErrValidation)
	}

	redirectURI := strings.TrimSpace(req.RedirectURI)
	if redirectURI == "" {
		redirectURI = strings.TrimSpace(u.client.RedirectURI)
	}
	if redirectURI == "" {
		return nil, fmt.Errorf("%w: redirect_uri is required", domain.ErrValidation)
	}

	scopes := tiktok.NormalizeScopes(req.Scopes)
	if len(scopes) == 0 {
		scopes = tiktok.NormalizeScopes(u.client.DefaultScopes)
	}
	state, expiresAt, err := u.state.issue(tenantID, actorID, redirectURI, scopes, req.StateNonce)
	if err != nil {
		return nil, err
	}
	authURL, err := u.client.BuildAuthorizationURL(tiktok.AuthorizationURLRequest{
		State:           state,
		RedirectURI:     redirectURI,
		Scopes:          scopes,
		DisableAutoAuth: req.DisableAutoAuth,
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %v", domain.ErrValidation, err)
	}
	return &domain.AuthorizationURLResponse{
		AuthorizationURL: authURL,
		State:            state,
		RedirectURI:      redirectURI,
		Scopes:           scopes,
		ExpiresAt:        expiresAt,
	}, nil
}

func (u *tiktokUsecase) ExchangeCode(ctx context.Context, tenantID, actorID string, req domain.ExchangeCodeRequest) (*domain.ExchangeCodeResponse, error) {
	if u.client == nil {
		return nil, domain.ErrTikTokNotConfigured
	}
	code := strings.TrimSpace(req.Code)
	if code == "" {
		return nil, fmt.Errorf("%w: code is required", domain.ErrValidation)
	}
	tenantID = strings.TrimSpace(tenantID)
	if tenantID == "" {
		return nil, fmt.Errorf("%w: tenant_id is required", domain.ErrValidation)
	}
	actorID = strings.TrimSpace(actorID)
	redirectURI := strings.TrimSpace(req.RedirectURI)
	if redirectURI == "" {
		redirectURI = strings.TrimSpace(u.client.RedirectURI)
	}
	if redirectURI == "" {
		return nil, fmt.Errorf("%w: redirect_uri is required", domain.ErrValidation)
	}
	if u.state.enabled() {
		if strings.TrimSpace(req.State) == "" {
			return nil, fmt.Errorf("%w: state is required", domain.ErrValidation)
		}
		if _, err := u.state.verify(req.State, tenantID, actorID, redirectURI); err != nil {
			return nil, err
		}
	}

	tokenResp, err := u.client.FetchAccessTokenWithRedirectURI(ctx, code, redirectURI)
	if err != nil {
		return nil, err
	}

	now := u.clock.Now()
	stored := tiktok.TokenFromResponse(tokenResp, now)

	userInfo, err := u.client.GetUserInfo(ctx, stored.AccessToken)
	if err != nil {
		return nil, fmt.Errorf("fetch TikTok profile: %w", err)
	}

	metadata := map[string]any{
		"scope":        stored.Scope,
		"scopes":       parseScopeList(stored.Scope),
		"union_id":     userInfo.UnionID,
		"avatar_url":   userInfo.AvatarURL,
		"username":     userInfo.Username,
		"connected_by": actorID,
	}

	connTokens := &domain.StoredConnectionTokens{
		TenantID:          tenantID,
		Platform:          domain.PlatformTikTok,
		ExternalAccountID: stored.OpenID,
		AccessToken:       stored.AccessToken,
		RefreshToken:      stored.RefreshToken,
		AccessExpiresAt:   stored.AccessExpiresAt,
		RefreshExpiresAt:  stored.RefreshExpiresAt,
		Status:            domain.ConnectionStatusActive,
	}

	accountName := strings.TrimSpace(userInfo.DisplayName)
	if accountName == "" {
		accountName = stored.OpenID
	}

	connection, err := u.repo.UpsertConnection(ctx, connTokens, accountName, metadata)
	if err != nil {
		return nil, err
	}

	return &domain.ExchangeCodeResponse{
		Connection: *connection,
		Profile: domain.ConnectionProfile{
			ConnectionID: connection.ID,
			OpenID:       userInfo.OpenID,
			UnionID:      userInfo.UnionID,
			DisplayName:  userInfo.DisplayName,
			AvatarURL:    userInfo.AvatarURL,
		},
	}, nil
}

func (u *tiktokUsecase) GetReadiness(ctx context.Context, tenantID, connectionID string) (*domain.TikTokReadinessResponse, error) {
	scopes := []string(nil)
	if u.client != nil {
		scopes = tiktok.NormalizeScopes(u.client.DefaultScopes)
	}
	grantedScopes := []string(nil)
	if connID := strings.TrimSpace(connectionID); connID != "" && u.repo != nil {
		conn, err := u.repo.GetConnection(ctx, strings.TrimSpace(tenantID), connID)
		if err == nil && conn.Metadata != nil {
			grantedScopes = scopesFromMetadata(conn.Metadata)
		}
	}

	missing := make([]string, 0, 4)
	if u.client == nil || strings.TrimSpace(u.client.ClientKey) == "" {
		missing = append(missing, "TIKTOK_CLIENT_KEY")
	}
	if u.client == nil || strings.TrimSpace(u.client.ClientSecret) == "" {
		missing = append(missing, "TIKTOK_CLIENT_SECRET")
	}
	redirectConfigured := u.client != nil && strings.TrimSpace(u.client.RedirectURI) != ""
	if !redirectConfigured {
		missing = append(missing, "TIKTOK_REDIRECT_URI")
	}
	stateProtection := u.state.enabled()
	if !stateProtection {
		missing = append(missing, "TIKTOK_OAUTH_STATE_SECRET >= 32 bytes")
	}
	if !u.options.CredentialEncryptionConfigured {
		missing = append(missing, "PLATFORM_TOKEN_ENCRYPTION_KEY")
	}

	oauthConfigured := u.client != nil && len(missing) == 0
	contentScopes := []string{"video.publish"}
	hasContentScope := hasAnyScope(scopes, contentScopes) || hasAnyScope(grantedScopes, contentScopes)
	canConnect := u.client != nil && strings.TrimSpace(u.client.ClientKey) != "" &&
		strings.TrimSpace(u.client.ClientSecret) != "" && redirectConfigured && stateProtection &&
		u.options.CredentialEncryptionConfigured

	requiredActions := make([]string, 0, 8)
	if len(missing) > 0 {
		requiredActions = append(requiredActions, "Configure missing TikTok OAuth environment variables")
	}
	if !hasContentScope {
		requiredActions = append(requiredActions, "Request and add video.publish scope before using Content Posting API")
	}
	requiredActions = append(requiredActions,
		"Request TikTok LIVE/RTMP access or provide an official creator stream key before pushing Livento AI video to TikTok LIVE",
		"Apply for TikTok LIVE Embed domain allowlist before embedding LIVE rooms in Livento UI",
	)

	return &domain.TikTokReadinessResponse{
		Platform:             domain.PlatformTikTok,
		CanConnectAccount:    canConnect,
		CanPublishDirectPost: hasContentScope && canConnect,
		CanPublishLiveRTMP:   u.options.LiveRTMPEnabled && canConnect,
		OAuth: domain.TikTokOAuthReadiness{
			Configured:            oauthConfigured,
			RedirectURIConfigured: redirectConfigured,
			StateProtection:       stateProtection,
			Scopes:                scopes,
			MissingConfig:         missing,
		},
		Live: domain.TikTokLiveReadiness{
			PublicCreateLiveAPIAvailable: false,
			ManualRTMPRequired:           true,
			RTMPPublishingEnabled:        u.options.LiveRTMPEnabled,
			EmbedDomain:                  strings.TrimSpace(u.options.LiveEmbedDomain),
			EmbedDomainApproved:          u.options.LiveEmbedApproved,
			SupportedModes: []string{
				"oauth_account_connection",
				"content_posting_direct_post",
				"live_embed_existing_room",
				"livekit_rtmp_egress_with_tiktok_stream_key",
			},
			Notes: []string{
				"TikTok public developer docs expose LIVE embed, but not a general API for creating LIVE rooms or retrieving RTMP stream keys.",
				"Livento can publish to TikTok LIVE through LiveKit RTMP egress only after TikTok or the creator provides an official RTMP ingest URL and stream key.",
			},
		},
		ContentPosting: domain.TikTokContentPostReadiness{
			EnabledByScope: hasContentScope,
			RequiredScopes: contentScopes,
			GrantedScopes:  grantedScopes,
		},
		RequiredActions: requiredActions,
	}, nil
}

func (u *tiktokUsecase) BuildLiveEmbed(ctx context.Context, tenantID string, req domain.TikTokLiveEmbedRequest) (*domain.TikTokLiveEmbedResponse, error) {
	_ = ctx
	_ = tenantID
	domainName := strings.TrimSpace(req.EmbedDomain)
	if domainName == "" {
		domainName = strings.TrimSpace(u.options.LiveEmbedDomain)
	}
	embedURL, err := tiktok.BuildLiveEmbedURL(tiktok.LiveEmbedOptions{
		Username:    req.Username,
		EmbedDomain: domainName,
		Autoplay:    req.Autoplay,
		Muted:       req.Muted,
		Controls:    req.Controls,
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %v", domain.ErrValidation, err)
	}
	return &domain.TikTokLiveEmbedResponse{
		URL:                     embedURL,
		EmbedDomain:             domainName,
		RequiresDomainAllowlist: true,
		DomainApproved:          u.options.LiveEmbedApproved,
	}, nil
}

func (u *tiktokUsecase) ValidateRTMP(ctx context.Context, tenantID string, req domain.TikTokRTMPValidationRequest) (*domain.TikTokRTMPValidationResponse, error) {
	_ = ctx
	_ = tenantID
	rtmpURL := strings.TrimSpace(req.RTMPURL)
	var err error
	if rtmpURL == "" {
		rtmpURL, err = tiktok.BuildRTMPURL(req.StreamURL, req.StreamKey)
	} else {
		err = tiktok.ValidateRTMPURL(rtmpURL)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %v", domain.ErrValidation, err)
	}
	return &domain.TikTokRTMPValidationResponse{
		RTMPURL:     rtmpURL,
		RedactedURL: redactStreamKey(rtmpURL),
		Valid:       true,
	}, nil
}

func (u *tiktokUsecase) QueryCreatorInfo(ctx context.Context, tenantID, connectionID string) (*domain.TikTokCreatorInfo, error) {
	if u.client == nil {
		return nil, domain.ErrTikTokNotConfigured
	}
	tokens, err := u.ensureValidAccessToken(ctx, tenantID, connectionID)
	if err != nil {
		return nil, err
	}
	info, err := u.client.QueryCreatorInfo(ctx, tokens.AccessToken)
	if err != nil {
		return nil, err
	}
	return &domain.TikTokCreatorInfo{
		CreatorAvatarURL:        info.CreatorAvatarURL,
		CreatorUsername:         info.CreatorUsername,
		CreatorNickname:         info.CreatorNickname,
		PrivacyLevelOptions:     info.PrivacyLevelOptions,
		CommentDisabled:         info.CommentDisabled,
		DuetDisabled:            info.DuetDisabled,
		StitchDisabled:          info.StitchDisabled,
		MaxVideoPostDurationSec: info.MaxVideoPostDurationSec,
	}, nil
}

func (u *tiktokUsecase) InitDirectVideoPost(ctx context.Context, tenantID, connectionID string, req domain.TikTokDirectVideoPostRequest) (*domain.TikTokDirectVideoPostResponse, error) {
	if u.client == nil {
		return nil, domain.ErrTikTokNotConfigured
	}
	tokens, err := u.ensureValidAccessToken(ctx, tenantID, connectionID)
	if err != nil {
		return nil, err
	}
	result, err := u.client.InitDirectVideoPost(ctx, tokens.AccessToken, tiktok.DirectVideoPostRequest{
		PostInfo: tiktok.DirectPostInfo{
			Title:                 req.PostInfo.Title,
			PrivacyLevel:          req.PostInfo.PrivacyLevel,
			DisableDuet:           req.PostInfo.DisableDuet,
			DisableComment:        req.PostInfo.DisableComment,
			DisableStitch:         req.PostInfo.DisableStitch,
			VideoCoverTimestampMS: req.PostInfo.VideoCoverTimestampMS,
			BrandContentToggle:    req.PostInfo.BrandContentToggle,
			BrandOrganicToggle:    req.PostInfo.BrandOrganicToggle,
			IsAIGC:                req.PostInfo.IsAIGC,
		},
		SourceInfo: tiktok.VideoSourceInfo{
			Source:          req.SourceInfo.Source,
			VideoURL:        req.SourceInfo.VideoURL,
			VideoSize:       req.SourceInfo.VideoSize,
			ChunkSize:       req.SourceInfo.ChunkSize,
			TotalChunkCount: req.SourceInfo.TotalChunkCount,
		},
	})
	if err != nil {
		return nil, err
	}
	return &domain.TikTokDirectVideoPostResponse{
		PublishID: result.PublishID,
		UploadURL: result.UploadURL,
	}, nil
}

func (u *tiktokUsecase) FetchPostStatus(ctx context.Context, tenantID, connectionID string, req domain.TikTokPostStatusRequest) (*domain.TikTokPostStatusResponse, error) {
	if u.client == nil {
		return nil, domain.ErrTikTokNotConfigured
	}
	tokens, err := u.ensureValidAccessToken(ctx, tenantID, connectionID)
	if err != nil {
		return nil, err
	}
	status, err := u.client.FetchPostStatus(ctx, tokens.AccessToken, req.PublishID)
	if err != nil {
		return nil, err
	}
	return &domain.TikTokPostStatusResponse{
		Status:                  status.Status,
		FailReason:              status.FailReason,
		PubliclyAvailablePostID: status.PubliclyAvailablePostID,
		UploadedBytes:           status.UploadedBytes,
		DownloadedBytes:         status.DownloadedBytes,
	}, nil
}

func (u *tiktokUsecase) RefreshConnection(ctx context.Context, tenantID, connectionID string) (*domain.PlatformConnection, error) {
	if u.client == nil {
		return nil, domain.ErrTikTokNotConfigured
	}

	tokens, err := u.ensureValidAccessToken(ctx, tenantID, connectionID)
	if err != nil {
		return nil, err
	}
	_ = tokens
	return u.repo.GetConnection(ctx, tenantID, connectionID)
}

func (u *tiktokUsecase) RevokeConnection(ctx context.Context, tenantID, connectionID string) error {
	if u.client == nil {
		return domain.ErrTikTokNotConfigured
	}

	tokens, err := u.repo.GetConnectionTokens(ctx, tenantID, connectionID)
	if err != nil {
		return err
	}
	if tokens.AccessToken != "" {
		if err := u.client.RevokeAccess(ctx, tokens.AccessToken); err != nil {
			u.logger.Warn("TikTok revoke failed", "connection_id", connectionID, "error", err)
		}
	}
	return u.repo.MarkConnectionDisconnected(ctx, tenantID, connectionID)
}

func (u *tiktokUsecase) ListConnections(ctx context.Context, tenantID string) ([]*domain.PlatformConnection, error) {
	return u.repo.ListConnections(ctx, tenantID, domain.PlatformTikTok)
}

func (u *tiktokUsecase) GetConnection(ctx context.Context, tenantID, connectionID string) (*domain.PlatformConnection, error) {
	return u.repo.GetConnection(ctx, tenantID, connectionID)
}

func (u *tiktokUsecase) GetConnectionProfile(ctx context.Context, tenantID, connectionID string) (*domain.ConnectionProfile, error) {
	if u.client == nil {
		return nil, domain.ErrTikTokNotConfigured
	}

	tokens, err := u.ensureValidAccessToken(ctx, tenantID, connectionID)
	if err != nil {
		return nil, err
	}

	userInfo, err := u.client.GetUserInfo(ctx, tokens.AccessToken)
	if err != nil {
		return nil, err
	}

	return &domain.ConnectionProfile{
		ConnectionID: connectionID,
		OpenID:       userInfo.OpenID,
		UnionID:      userInfo.UnionID,
		DisplayName:  userInfo.DisplayName,
		AvatarURL:    userInfo.AvatarURL,
	}, nil
}

func (u *tiktokUsecase) GetOrderStatus(ctx context.Context, tenantID, internalOrderID string) (*domain.OrderStatusResponse, error) {
	order, err := u.repo.GetTradeOrderByInternalID(ctx, domain.PlatformTikTok, internalOrderID)
	if err != nil {
		return nil, err
	}
	if order.TenantID != "" && order.TenantID != tenantID {
		return nil, domain.ErrOrderNotFound
	}

	return &domain.OrderStatusResponse{
		InternalOrderID: order.InternalOrderID,
		TradeOrderID:    order.TradeOrderID,
		Status:          order.Status,
		IsFulfilled:     order.Status == domain.OrderStatusSuccess,
		IsSandbox:       order.IsSandbox,
	}, nil
}

func (u *tiktokUsecase) ValidateWebhook(signatureHeader string, rawBody []byte) error {
	if u.client == nil {
		return domain.ErrTikTokNotConfigured
	}
	return tiktok.VerifyWebhookSignature(u.client.ClientSecret, signatureHeader, string(rawBody))
}

func (u *tiktokUsecase) ProcessWebhook(ctx context.Context, rawBody []byte) error {
	var payload tiktok.WebhookPayload
	if err := decodeJSON(rawBody, &payload); err != nil {
		return fmt.Errorf("%w: invalid webhook payload", domain.ErrValidation)
	}
	return newWebhookProcessor(u.repo, nil, nil, u.clock, u.logger).processTikTok(ctx, payload)
}

func (u *tiktokUsecase) HandleWebhook(ctx context.Context, signatureHeader string, rawBody []byte) error {
	if err := u.ValidateWebhook(signatureHeader, rawBody); err != nil {
		return err
	}
	return u.ProcessWebhook(ctx, rawBody)
}

func (u *tiktokUsecase) ensureValidAccessToken(ctx context.Context, tenantID, connectionID string) (*domain.StoredConnectionTokens, error) {
	tokens, err := u.repo.GetConnectionTokens(ctx, tenantID, connectionID)
	if err != nil {
		return nil, err
	}
	if tokens.Status == domain.ConnectionStatusDisconnected {
		return nil, domain.ErrTokenExpired
	}

	now := u.clock.Now()
	if now.Add(10 * time.Minute).Before(tokens.AccessExpiresAt) {
		return tokens, nil
	}
	if now.After(tokens.RefreshExpiresAt) {
		_ = u.repo.UpdateConnectionTokens(ctx, connectionID, tokens, domain.ConnectionStatusExpired)
		return nil, domain.ErrTokenExpired
	}

	tokenResp, err := u.client.RefreshAccessToken(ctx, tokens.RefreshToken)
	if err != nil {
		return nil, fmt.Errorf("refresh TikTok token: %w", err)
	}

	refreshed := tiktok.TokenFromResponse(tokenResp, now)
	tokens.AccessToken = refreshed.AccessToken
	tokens.AccessExpiresAt = refreshed.AccessExpiresAt
	if refreshed.RefreshToken != "" {
		tokens.RefreshToken = refreshed.RefreshToken
		tokens.RefreshExpiresAt = refreshed.RefreshExpiresAt
	}

	if err := u.repo.UpdateConnectionTokens(ctx, connectionID, tokens, domain.ConnectionStatusActive); err != nil {
		return nil, err
	}
	return tokens, nil
}

func decodeJSON(raw []byte, dst any) error {
	if len(raw) == 0 {
		return fmt.Errorf("empty body")
	}
	return json.Unmarshal(raw, dst)
}

func parseScopeList(scopeCSV string) []string {
	if strings.TrimSpace(scopeCSV) == "" {
		return nil
	}
	return tiktok.NormalizeScopes(strings.Split(scopeCSV, ","))
}

func scopesFromMetadata(metadata map[string]any) []string {
	if len(metadata) == 0 {
		return nil
	}
	if raw, ok := metadata["scopes"].([]any); ok {
		scopes := make([]string, 0, len(raw))
		for _, item := range raw {
			if scope, ok := item.(string); ok {
				scopes = append(scopes, scope)
			}
		}
		return tiktok.NormalizeScopes(scopes)
	}
	if raw, ok := metadata["scopes"].([]string); ok {
		return tiktok.NormalizeScopes(raw)
	}
	if raw, ok := metadata["scope"].(string); ok {
		return parseScopeList(raw)
	}
	return nil
}

func hasAnyScope(actual []string, required []string) bool {
	if len(actual) == 0 || len(required) == 0 {
		return false
	}
	seen := make(map[string]struct{}, len(actual))
	for _, scope := range actual {
		seen[scope] = struct{}{}
	}
	for _, scope := range required {
		if _, ok := seen[scope]; ok {
			return true
		}
	}
	return false
}

func redactStreamKey(rawURL string) string {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return ""
	}
	lastSlash := strings.LastIndex(rawURL, "/")
	if lastSlash < 0 || lastSlash == len(rawURL)-1 {
		return rawURL
	}
	return rawURL[:lastSlash+1] + "****"
}
