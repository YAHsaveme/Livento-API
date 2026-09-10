package usecase

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/cmd/platform-connector-service/internal/provideroauth"
	"github.com/livento/livento/pkg/config"
)

type PlatformOAuthOptions struct {
	StateSecret                    string
	StateTTL                       time.Duration
	AllowedRedirectOrigins         []string
	AppEnvironment                 string
	CredentialEncryptionConfigured bool
}

type PlatformOAuthService struct {
	repository domain.PlatformRepository
	providers  map[string]provideroauth.Provider
	state      platformOAuthStateSigner
	clock      Clock
	options    PlatformOAuthOptions
}

func NewPlatformOAuthService(repository domain.PlatformRepository, providers []provideroauth.Provider, options PlatformOAuthOptions, clock Clock) *PlatformOAuthService {
	if clock == nil {
		clock = realClock{}
	}
	providerMap := make(map[string]provideroauth.Provider, len(providers))
	for _, provider := range providers {
		if provider != nil {
			providerMap[provider.Platform()] = provider
		}
	}
	options.AllowedRedirectOrigins = normalizeOrigins(options.AllowedRedirectOrigins)
	return &PlatformOAuthService{
		repository: repository, providers: providerMap, clock: clock, options: options,
		state: newPlatformOAuthStateSigner(options.StateSecret, options.StateTTL, clock),
	}
}

func LoadPlatformOAuthProviders() []provideroauth.Provider {
	facebookVersion := strings.Trim(config.GetEnv("FACEBOOK_GRAPH_API_VERSION", ""), "/ ")
	facebookBase := ""
	if facebookVersion != "" {
		facebookBase = "https://graph.facebook.com/" + facebookVersion
	}
	return []provideroauth.Provider{
		provideroauth.NewYouTubeProvider(provideroauth.OAuthProviderConfig{
			Platform: domain.PlatformYouTube,
			ClientID: config.GetEnv("GOOGLE_CLIENT_ID", ""), ClientSecret: config.GetEnv("GOOGLE_CLIENT_SECRET", ""),
			AuthorizationURL: "https://accounts.google.com/o/oauth2/v2/auth",
			TokenURL:         "https://oauth2.googleapis.com/token",
			ProfileURL:       "https://www.googleapis.com/youtube/v3/channels?part=id,snippet&mine=true",
			Scopes:           []string{"https://www.googleapis.com/auth/youtube.force-ssl"},
			AuthParameters:   map[string]string{"access_type": "offline", "include_granted_scopes": "true", "prompt": "consent"},
		}),
		provideroauth.NewFacebookProvider(provideroauth.OAuthProviderConfig{
			Platform: domain.PlatformFacebook,
			ClientID: config.GetEnv("FACEBOOK_APP_ID", ""), ClientSecret: config.GetEnv("FACEBOOK_APP_SECRET", ""),
			AuthorizationURL: "https://www.facebook.com/dialog/oauth",
			TokenURL:         facebookBase + "/oauth/access_token",
			ProfileURL:       facebookBase + "/me/accounts?fields=id,name,access_token,category,tasks,picture",
			Scopes:           []string{"pages_manage_metadata", "pages_manage_posts", "pages_read_engagement", "pages_show_list"},
		}),
		provideroauth.NewTwitchProvider(provideroauth.OAuthProviderConfig{
			Platform: domain.PlatformTwitch,
			ClientID: config.GetEnv("TWITCH_CLIENT_ID", ""), ClientSecret: config.GetEnv("TWITCH_CLIENT_SECRET", ""),
			AuthorizationURL: "https://id.twitch.tv/oauth2/authorize",
			TokenURL:         "https://id.twitch.tv/oauth2/token",
			ProfileURL:       "https://api.twitch.tv/helix/users",
			Scopes: []string{
				"channel:read:stream_key",
				"user:read:chat",
				"user:write:chat",
				"user:bot",
				"channel:bot",
			},
		}),
		provideroauth.NewTikTokShopProvider(provideroauth.TikTokShopConfig{
			AppKey: config.GetEnv("TIKTOK_SHOP_APP_KEY", ""), AppSecret: config.GetEnv("TIKTOK_SHOP_APP_SECRET", ""),
			ServiceID:        config.GetEnv("TIKTOK_SHOP_SERVICE_ID", ""),
			AuthorizationURL: config.GetEnv("TIKTOK_SHOP_AUTHORIZATION_URL", "https://services.tiktokshop.com/open/authorize"),
			TokenURL:         config.GetEnv("TIKTOK_SHOP_TOKEN_URL", "https://auth.tiktok-shops.com/api/v2/token/get"),
			RefreshTokenURL:  config.GetEnv("TIKTOK_SHOP_REFRESH_TOKEN_URL", "https://auth.tiktok-shops.com/api/v2/token/refresh"),
			APIBaseURL:       config.GetEnv("TIKTOK_SHOP_API_BASE_URL", "https://open-api.tiktokglobalshop.com"),
		}),
	}
}

func (s *PlatformOAuthService) BuildAuthorizationURL(_ context.Context, tenantID, actorID, platform, redirectURI string) (*domain.PlatformAuthorizationURLResponse, error) {
	tenantID, actorID = strings.TrimSpace(tenantID), strings.TrimSpace(actorID)
	platform = normalizeCatalogPlatform(platform)
	redirectURI = strings.TrimSpace(redirectURI)
	if tenantID == "" || actorID == "" || redirectURI == "" {
		return nil, fmt.Errorf("%w: tenant, actor and redirect_uri are required", domain.ErrValidation)
	}
	provider, ok := s.providers[platform]
	if !ok {
		return nil, fmt.Errorf("%w: %s", domain.ErrPlatformOAuthUnavailable, platform)
	}
	if !provider.Configured() {
		return nil, fmt.Errorf("%w: %s", domain.ErrPlatformOAuthNotConfigured, strings.Join(provider.MissingConfiguration(), ", "))
	}
	if err := s.validateRedirectURI(redirectURI); err != nil {
		return nil, err
	}
	state, expiresAt, err := s.state.issue(platform, tenantID, actorID, redirectURI)
	if err != nil {
		return nil, err
	}
	authorizationURL, err := provider.AuthorizationURL(state, redirectURI)
	if err != nil {
		return nil, mapProviderError(err)
	}
	return &domain.PlatformAuthorizationURLResponse{
		Platform: platform, AuthorizationURL: authorizationURL, State: state, RedirectURI: redirectURI,
		Scopes: provider.Scopes(), ExpiresAt: expiresAt,
	}, nil
}

func (s *PlatformOAuthService) ExchangeCode(ctx context.Context, tenantID, actorID, platform, code, state, redirectURI string) (*domain.PlatformExchangeCodeResponse, error) {
	tenantID, actorID = strings.TrimSpace(tenantID), strings.TrimSpace(actorID)
	platform, code, state = normalizeCatalogPlatform(platform), strings.TrimSpace(code), strings.TrimSpace(state)
	redirectURI = strings.TrimSpace(redirectURI)
	if tenantID == "" || actorID == "" || code == "" || state == "" || redirectURI == "" {
		return nil, fmt.Errorf("%w: tenant, actor, code, state and redirect_uri are required", domain.ErrValidation)
	}
	provider, ok := s.providers[platform]
	if !ok {
		return nil, fmt.Errorf("%w: %s", domain.ErrPlatformOAuthUnavailable, platform)
	}
	if !s.options.CredentialEncryptionConfigured {
		return nil, domain.ErrCredentialEncryption
	}
	if err := s.validateRedirectURI(redirectURI); err != nil {
		return nil, err
	}
	if err := s.state.verify(state, platform, tenantID, actorID, redirectURI); err != nil {
		return nil, err
	}
	accounts, err := provider.Exchange(ctx, code, redirectURI)
	if err != nil {
		return nil, mapProviderError(err)
	}
	connections := make([]domain.PlatformConnection, 0, len(accounts))
	for _, account := range accounts {
		if strings.TrimSpace(account.ExternalAccountID) == "" || strings.TrimSpace(account.Token.AccessToken) == "" {
			continue
		}
		metadata := cloneMetadata(account.Metadata)
		metadata["connected_by"] = actorID
		metadata["avatar_url"] = account.AvatarURL
		metadata["scopes"] = append([]string(nil), account.Token.Scopes...)
		metadata["authorization_method"] = "oauth"
		stored := &domain.StoredConnectionTokens{
			TenantID: tenantID, Platform: platform, ExternalAccountID: account.ExternalAccountID,
			AccessToken: account.Token.AccessToken, RefreshToken: account.Token.RefreshToken,
			AccessExpiresAt: account.Token.AccessExpiresAt, RefreshExpiresAt: account.Token.RefreshExpiresAt,
			Scope: strings.Join(account.Token.Scopes, " "), Status: domain.ConnectionStatusActive,
		}
		if stored.RefreshToken == "" && platform != domain.PlatformFacebook {
			if existing, existingErr := s.repository.GetConnectionByExternalAccount(ctx, tenantID, platform, account.ExternalAccountID); existingErr == nil {
				if previous, tokenErr := s.repository.GetConnectionTokens(ctx, tenantID, existing.ID); tokenErr == nil {
					stored.RefreshToken = previous.RefreshToken
					if stored.RefreshExpiresAt.IsZero() {
						stored.RefreshExpiresAt = previous.RefreshExpiresAt
					}
				}
			}
		}
		connection, err := s.repository.UpsertConnection(ctx, stored, firstNonEmptyString(account.Name, account.ExternalAccountID), metadata)
		if err != nil {
			return nil, fmt.Errorf("store %s connection: %w", platform, err)
		}
		connections = append(connections, *connection)
	}
	if len(connections) == 0 {
		return nil, fmt.Errorf("%w: no eligible account was returned", domain.ErrValidation)
	}
	return &domain.PlatformExchangeCodeResponse{Platform: platform, Connections: connections}, nil
}

func (s *PlatformOAuthService) ListConnections(ctx context.Context, tenantID, platform string) ([]*domain.PlatformConnection, error) {
	platform = normalizeCatalogPlatform(platform)
	if _, ok := s.providers[platform]; !ok {
		return nil, fmt.Errorf("%w: %s", domain.ErrPlatformOAuthUnavailable, platform)
	}
	return s.repository.ListConnections(ctx, strings.TrimSpace(tenantID), platform)
}

func (s *PlatformOAuthService) Disconnect(ctx context.Context, tenantID, platform, connectionID string) error {
	platform = normalizeCatalogPlatform(platform)
	connection, err := s.repository.GetConnection(ctx, strings.TrimSpace(tenantID), strings.TrimSpace(connectionID))
	if err != nil {
		return err
	}
	if connection.Platform != platform {
		return domain.ErrConnectionNotFound
	}
	return s.repository.MarkConnectionDisconnected(ctx, tenantID, connectionID)
}

func (s *PlatformOAuthService) RefreshConnection(ctx context.Context, tenantID, platform, connectionID string) (*domain.PlatformConnection, error) {
	tenantID, connectionID = strings.TrimSpace(tenantID), strings.TrimSpace(connectionID)
	platform = normalizeCatalogPlatform(platform)
	provider, ok := s.providers[platform]
	if !ok {
		return nil, fmt.Errorf("%w: %s", domain.ErrPlatformOAuthUnavailable, platform)
	}
	if !s.options.CredentialEncryptionConfigured {
		return nil, domain.ErrCredentialEncryption
	}
	connection, err := s.repository.GetConnection(ctx, tenantID, connectionID)
	if err != nil {
		return nil, err
	}
	if connection.Platform != platform {
		return nil, domain.ErrConnectionNotFound
	}
	stored, err := s.repository.GetConnectionTokens(ctx, tenantID, connectionID)
	if err != nil {
		return nil, err
	}
	refreshed, err := provider.Refresh(ctx, provideroauth.TokenSet{
		AccessToken: stored.AccessToken, RefreshToken: stored.RefreshToken,
		AccessExpiresAt: stored.AccessExpiresAt, RefreshExpiresAt: stored.RefreshExpiresAt,
		Scopes: strings.Fields(stored.Scope),
	})
	if err != nil {
		return nil, mapProviderError(err)
	}
	stored.AccessToken = refreshed.AccessToken
	stored.RefreshToken = refreshed.RefreshToken
	stored.AccessExpiresAt = refreshed.AccessExpiresAt
	stored.RefreshExpiresAt = refreshed.RefreshExpiresAt
	stored.Scope = strings.Join(refreshed.Scopes, " ")
	if err := s.repository.UpdateConnectionTokens(ctx, connectionID, stored, domain.ConnectionStatusActive); err != nil {
		return nil, err
	}
	return s.repository.GetConnection(ctx, tenantID, connectionID)
}

// EnsureAccessToken returns a backend-only provider capability and refreshes it
// before expiry when possible. Callers must never expose the returned token to
// browsers, logs, events, or AI providers.
func (s *PlatformOAuthService) EnsureAccessToken(
	ctx context.Context,
	tenantID,
	platform,
	connectionID string,
	refreshBefore time.Duration,
) (string, error) {
	tenantID, connectionID = strings.TrimSpace(tenantID), strings.TrimSpace(connectionID)
	platform = normalizeCatalogPlatform(platform)
	connection, err := s.repository.GetConnection(ctx, tenantID, connectionID)
	if err != nil {
		return "", err
	}
	if connection.Platform != platform || connection.Status != domain.ConnectionStatusActive {
		return "", domain.ErrPlatformAuthorizationRequired
	}
	tokens, err := s.repository.GetConnectionTokens(ctx, tenantID, connectionID)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(tokens.AccessToken) == "" {
		return "", domain.ErrPlatformAuthorizationRequired
	}
	if refreshBefore < 0 {
		refreshBefore = 0
	}
	if tokens.AccessExpiresAt.IsZero() || tokens.AccessExpiresAt.After(s.clock.Now().UTC().Add(refreshBefore)) {
		return tokens.AccessToken, nil
	}
	provider, ok := s.providers[platform]
	if !ok || !provider.Configured() || !s.options.CredentialEncryptionConfigured || strings.TrimSpace(tokens.RefreshToken) == "" {
		return "", domain.ErrPlatformAuthorizationRequired
	}
	refreshed, err := provider.Refresh(ctx, provideroauth.TokenSet{
		AccessToken: tokens.AccessToken, RefreshToken: tokens.RefreshToken,
		AccessExpiresAt: tokens.AccessExpiresAt, RefreshExpiresAt: tokens.RefreshExpiresAt,
		Scopes: strings.Fields(tokens.Scope),
	})
	if err != nil || strings.TrimSpace(refreshed.AccessToken) == "" {
		return "", domain.ErrPlatformAuthorizationRequired
	}
	tokens.AccessToken = refreshed.AccessToken
	tokens.RefreshToken = refreshed.RefreshToken
	tokens.AccessExpiresAt = refreshed.AccessExpiresAt
	tokens.RefreshExpiresAt = refreshed.RefreshExpiresAt
	tokens.Scope = strings.Join(refreshed.Scopes, " ")
	if err := s.repository.UpdateConnectionTokens(ctx, connectionID, tokens, domain.ConnectionStatusActive); err != nil {
		return "", err
	}
	return refreshed.AccessToken, nil
}

func (s *PlatformOAuthService) validateRedirectURI(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" || parsed.RawQuery != "" {
		return fmt.Errorf("%w: invalid redirect_uri", domain.ErrValidation)
	}
	isDevelopment := !strings.EqualFold(strings.TrimSpace(s.options.AppEnvironment), "production")
	if parsed.Scheme != "https" && !(isDevelopment && parsed.Scheme == "http" && (parsed.Hostname() == "localhost" || parsed.Hostname() == "127.0.0.1")) {
		return fmt.Errorf("%w: redirect_uri must use HTTPS", domain.ErrValidation)
	}
	origin := strings.ToLower(parsed.Scheme + "://" + parsed.Host)
	for _, allowed := range s.options.AllowedRedirectOrigins {
		if origin == allowed {
			return nil
		}
	}
	if isDevelopment && len(s.options.AllowedRedirectOrigins) == 0 {
		return nil
	}
	return fmt.Errorf("%w: redirect_uri origin is not allowed", domain.ErrValidation)
}

func normalizeOrigins(values []string) []string {
	seen := map[string]struct{}{}
	result := make([]string, 0, len(values))
	for _, value := range values {
		parsed, err := url.Parse(strings.TrimSpace(value))
		if err != nil || parsed.Scheme == "" || parsed.Host == "" {
			continue
		}
		origin := strings.ToLower(parsed.Scheme + "://" + parsed.Host)
		if _, ok := seen[origin]; ok {
			continue
		}
		seen[origin] = struct{}{}
		result = append(result, origin)
	}
	sort.Strings(result)
	return result
}

func mapProviderError(err error) error {
	switch {
	case errors.Is(err, provideroauth.ErrNotConfigured):
		return domain.ErrPlatformOAuthNotConfigured
	case errors.Is(err, provideroauth.ErrNoAccounts):
		return fmt.Errorf("%w: no eligible account found", domain.ErrValidation)
	default:
		return err
	}
}

func cloneMetadata(source map[string]any) map[string]any {
	result := make(map[string]any, len(source)+4)
	for key, value := range source {
		result[key] = value
	}
	return result
}

func firstNonEmptyString(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}
