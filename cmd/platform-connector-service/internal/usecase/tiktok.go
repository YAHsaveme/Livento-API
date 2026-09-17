package usecase

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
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
	state, expiresAt, err := u.state.issue(tenantID, actorID, redirectURI, scopes, "")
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
	if u.repo == nil {
		return nil, domain.ErrTikTokNotConfigured
	}
	if err := u.repo.RegisterOAuthState(ctx, domain.PlatformTikTok, tenantID, actorID, state, expiresAt); err != nil {
		return nil, err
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
	if _, err := u.state.verify(req.State, tenantID, actorID, redirectURI); err != nil {
		return nil, err
	}

	if !u.options.CredentialEncryptionConfigured {
		return nil, domain.ErrCredentialEncryption
	}
	if u.repo == nil {
		return nil, domain.ErrTikTokNotConfigured
	}
	if err := u.repo.ConsumeOAuthState(ctx, domain.PlatformTikTok, tenantID, actorID, req.State, u.clock.Now()); err != nil {
		return nil, err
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
		"scope":                         stored.Scope,
		"scopes":                        parseScopeList(stored.Scope),
		"union_id":                      userInfo.UnionID,
		"avatar_url":                    userInfo.AvatarURL,
		"username":                      userInfo.Username,
		"connected_by":                  actorID,
		"authorization_granted_at_unix": now.Unix(),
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
	connectionActive := false
	var webhookActivity *domain.TikTokWebhookActivity
	if connID := strings.TrimSpace(connectionID); connID != "" && u.repo != nil {
		conn, err := u.repo.GetConnection(ctx, strings.TrimSpace(tenantID), connID)
		if err == nil && conn != nil && conn.Platform == domain.PlatformTikTok && conn.TenantID == strings.TrimSpace(tenantID) && conn.ID == connID {
			grantedScopes = scopesFromMetadata(conn.Metadata)
			connectionActive = conn.Status == domain.ConnectionStatusActive
			webhookActivity, err = u.repo.GetTikTokWebhookActivity(ctx, conn.TenantID, conn.ID)
			if err != nil {
				return nil, fmt.Errorf("read TikTok webhook activity: %w", err)
			}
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
	hasContentScope := hasAnyScope(grantedScopes, contentScopes)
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
		CanPublishDirectPost: hasContentScope && canConnect && connectionActive,
		CanReadPublicVideos:  hasAnyScope(grantedScopes, []string{"video.list"}) && canConnect && connectionActive,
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
		WebhookActivity: webhookActivity,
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
	if !isTikTokConnection(tokens, tenantID, connectionID) {
		return domain.ErrConnectionNotFound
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
	connection, err := u.repo.GetConnection(ctx, tenantID, connectionID)
	if err != nil {
		return nil, err
	}
	if connection == nil || connection.Platform != domain.PlatformTikTok || connection.TenantID != tenantID || connection.ID != connectionID {
		return nil, domain.ErrConnectionNotFound
	}
	return connection, nil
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
	if order == nil || tenantID == "" || order.TenantID != tenantID {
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
	if !isTikTokConnection(tokens, tenantID, connectionID) {
		return nil, domain.ErrConnectionNotFound
	}
	if tokens.Status == domain.ConnectionStatusDisconnected {
		return nil, domain.ErrTokenExpired
	}
	if tokens.Status == domain.ConnectionStatusActive && tokens.AccessToken != "" && u.clock.Now().Add(10*time.Minute).Before(tokens.AccessExpiresAt) {
		return tokens, nil
	}
	tokens, err = u.repo.WithConnectionTokenRefresh(ctx, tenantID, connectionID, func(refreshCtx context.Context, current *domain.StoredConnectionTokens) (bool, error) {
		if !isTikTokConnection(current, tenantID, connectionID) {
			return false, domain.ErrConnectionNotFound
		}
		if current.Status == domain.ConnectionStatusDisconnected {
			return false, domain.ErrTokenExpired
		}
		now := u.clock.Now()
		if current.Status == domain.ConnectionStatusActive && current.AccessToken != "" && now.Add(10*time.Minute).Before(current.AccessExpiresAt) {
			return false, nil
		}
		if current.RefreshToken == "" || !now.Before(current.RefreshExpiresAt) {
			current.Status = domain.ConnectionStatusExpired
			return true, nil
		}
		if u.client == nil {
			return false, domain.ErrTikTokNotConfigured
		}
		response, err := u.client.RefreshAccessToken(refreshCtx, current.RefreshToken)
		if err != nil {
			return false, fmt.Errorf("refresh TikTok token: %w", err)
		}
		refreshed := tiktok.TokenFromResponse(response, now)
		if strings.TrimSpace(refreshed.AccessToken) == "" || !refreshed.AccessExpiresAt.After(now) || (refreshed.OpenID != "" && refreshed.OpenID != current.ExternalAccountID) {
			return false, domain.ErrPlatformAuthorizationRequired
		}
		current.AccessToken, current.AccessExpiresAt = refreshed.AccessToken, refreshed.AccessExpiresAt
		// Persist the granted scope set, including an empty set; never retain revoked permissions.
		current.Scope = refreshed.Scope
		if refreshed.RefreshToken != "" {
			current.RefreshToken, current.RefreshExpiresAt = refreshed.RefreshToken, refreshed.RefreshExpiresAt
		}
		current.Status = domain.ConnectionStatusActive
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	if tokens.Status != domain.ConnectionStatusActive {
		return nil, domain.ErrTokenExpired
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

func isTikTokConnection(tokens *domain.StoredConnectionTokens, tenantID, connectionID string) bool {
	return tokens != nil && tenantID != "" && connectionID != "" && tokens.Platform == domain.PlatformTikTok && tokens.TenantID == tenantID && tokens.ConnectionID == connectionID
}

func tiktokPostIDs(ids []int64) []string {
	result := make([]string, len(ids))
	for i, id := range ids {
		result[i] = strconv.FormatInt(id, 10)
	}
	return result
}
