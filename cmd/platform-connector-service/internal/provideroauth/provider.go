package provideroauth

import (
	"context"
	"errors"
	"time"
)

var (
	ErrNotConfigured = errors.New("OAuth provider is not configured")
	ErrProvider      = errors.New("OAuth provider request failed")
	ErrNoAccounts    = errors.New("OAuth provider returned no eligible accounts")
)

type TokenSet struct {
	AccessToken      string
	RefreshToken     string
	AccessExpiresAt  time.Time
	RefreshExpiresAt time.Time
	Scopes           []string
}

type Account struct {
	ExternalAccountID string
	Name              string
	AvatarURL         string
	Token             TokenSet
	Metadata          map[string]any
}

type Provider interface {
	Platform() string
	Configured() bool
	MissingConfiguration() []string
	Scopes() []string
	AuthorizationURL(state, redirectURI string) (string, error)
	Exchange(ctx context.Context, code, redirectURI string) ([]Account, error)
	Refresh(ctx context.Context, token TokenSet) (TokenSet, error)
}
