package usecase

import (
	"context"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/cmd/platform-connector-service/internal/provideroauth"
	"strings"
	"time"
)

func (s *PlatformOAuthService) refreshConnectionTokens(ctx context.Context, tenantID, platform, connectionID string, refreshBefore time.Duration, force bool) (*domain.StoredConnectionTokens, error) {
	tokens, err := s.repository.GetConnectionTokens(ctx, tenantID, connectionID)
	if err != nil {
		return nil, err
	}
	if err := validatePlatformTokenIdentity(tokens, tenantID, platform, connectionID); err != nil {
		return nil, err
	}
	if refreshBefore < 0 {
		refreshBefore = 0
	}
	if !force && platformTokenIsCurrent(tokens, s.clock.Now(), refreshBefore) {
		return tokens, nil
	}
	provider, ok := s.providers[platform]
	if !ok {
		if force {
			return nil, domain.ErrPlatformOAuthUnavailable
		}
		return nil, domain.ErrPlatformAuthorizationRequired
	}
	if !s.options.CredentialEncryptionConfigured {
		return nil, domain.ErrCredentialEncryption
	}
	if !provider.Configured() {
		return nil, domain.ErrPlatformOAuthNotConfigured
	}
	revision := tokens.Revision
	grantRevision := tokens.ShopGrantRevision
	return s.repository.WithConnectionTokenRefresh(ctx, tenantID, connectionID, func(refreshCtx context.Context, current *domain.StoredConnectionTokens) (bool, error) {
		if err := validatePlatformTokenIdentity(current, tenantID, platform, connectionID); err != nil {
			return false, err
		}
		now := s.clock.Now()
		// A concurrent manual refresh also reuses the token rotated since its original read.
		if platformTokenIsCurrent(current, now, refreshBefore) && (!force || (revision != "" && current.Revision != revision) || (grantRevision != "" && current.ShopGrantRevision != grantRevision)) {
			return false, nil
		}
		if current.RefreshToken == "" && platform != domain.PlatformFacebook {
			return false, domain.ErrPlatformAuthorizationRequired
		}
		if !current.RefreshExpiresAt.IsZero() && !current.RefreshExpiresAt.After(now) {
			return false, domain.ErrPlatformAuthorizationRequired
		}
		refreshed, err := provider.Refresh(refreshCtx, provideroauth.TokenSet{
			AccessToken: current.AccessToken, RefreshToken: current.RefreshToken,
			AccessExpiresAt: current.AccessExpiresAt, RefreshExpiresAt: current.RefreshExpiresAt,
			Scopes: strings.Fields(current.Scope), ShopSellerOpenID: current.ShopSellerOpenID,
		})
		if err != nil {
			return false, mapProviderError(err)
		}
		if strings.TrimSpace(refreshed.AccessToken) == "" || (!refreshed.AccessExpiresAt.IsZero() && !refreshed.AccessExpiresAt.After(now)) {
			return false, domain.ErrPlatformAuthorizationRequired
		}
		current.AccessToken, current.AccessExpiresAt = refreshed.AccessToken, refreshed.AccessExpiresAt
		if refreshed.RefreshToken != "" {
			current.RefreshToken = refreshed.RefreshToken
		}
		if !refreshed.RefreshExpiresAt.IsZero() {
			current.RefreshExpiresAt = refreshed.RefreshExpiresAt
		}
		if refreshed.Scopes != nil {
			current.Scope = strings.Join(refreshed.Scopes, " ")
		}
		current.Status = domain.ConnectionStatusActive
		return true, nil
	})
}

func validatePlatformTokenIdentity(tokens *domain.StoredConnectionTokens, tenantID, platform, connectionID string) error {
	if tokens == nil || tenantID == "" || connectionID == "" || tokens.TenantID != tenantID || tokens.ConnectionID != connectionID || tokens.Platform != platform || tokens.ExternalAccountID == "" {
		return domain.ErrConnectionNotFound
	}
	if tokens.Status != domain.ConnectionStatusActive || strings.TrimSpace(tokens.AccessToken) == "" {
		return domain.ErrPlatformAuthorizationRequired
	}
	return nil
}
func platformTokenIsCurrent(tokens *domain.StoredConnectionTokens, now time.Time, refreshBefore time.Duration) bool {
	return tokens.AccessExpiresAt.IsZero() || tokens.AccessExpiresAt.After(now.Add(refreshBefore))
}
