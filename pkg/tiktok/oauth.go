package tiktok

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// TokenResponse is returned when exchanging or refreshing tokens.
type TokenResponse struct {
	AccessToken      string `json:"access_token"`
	ExpiresIn        int64  `json:"expires_in"`
	OpenID           string `json:"open_id"`
	RefreshToken     string `json:"refresh_token"`
	RefreshExpiresIn int64  `json:"refresh_expires_in"`
	Scope            string `json:"scope"`
	TokenType        string `json:"token_type"`
}

// TokenErrorResponse is returned on OAuth errors.
type TokenErrorResponse struct {
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description"`
	LogID            string `json:"log_id"`
}

// StoredToken represents persisted OAuth credentials.
type StoredToken struct {
	OpenID           string    `json:"open_id"`
	AccessToken      string    `json:"access_token"`
	AccessExpiresAt  time.Time `json:"access_expires_at"`
	RefreshToken     string    `json:"refresh_token"`
	RefreshExpiresAt time.Time `json:"refresh_expires_at"`
	Scope            string    `json:"scope"`
}

// AuthorizationURLRequest describes a TikTok Login Kit authorization redirect.
type AuthorizationURLRequest struct {
	State           string
	RedirectURI     string
	Scopes          []string
	DisableAutoAuth *bool
}

// IsAccessTokenExpired checks access token expiry with a 10-minute buffer.
func (t *StoredToken) IsAccessTokenExpired() bool {
	return time.Now().Add(10 * time.Minute).After(t.AccessExpiresAt)
}

// IsRefreshTokenExpired checks refresh token expiry.
func (t *StoredToken) IsRefreshTokenExpired() bool {
	return time.Now().After(t.RefreshExpiresAt)
}

// BuildAuthorizationURL builds the TikTok Login Kit authorization URL.
func (c *Client) BuildAuthorizationURL(req AuthorizationURLRequest) (string, error) {
	if strings.TrimSpace(c.ClientKey) == "" {
		return "", fmt.Errorf("client key is required")
	}
	state := strings.TrimSpace(req.State)
	if state == "" {
		return "", fmt.Errorf("state is required")
	}
	redirectURI := strings.TrimSpace(req.RedirectURI)
	if redirectURI == "" {
		redirectURI = strings.TrimSpace(c.RedirectURI)
	}
	if redirectURI == "" {
		return "", fmt.Errorf("redirect_uri is required")
	}
	scopes := NormalizeScopes(req.Scopes)
	if len(scopes) == 0 {
		scopes = NormalizeScopes(c.DefaultScopes)
	}
	if len(scopes) == 0 {
		return "", fmt.Errorf("at least one scope is required")
	}

	authURL := strings.TrimSpace(c.AuthorizationURL)
	if authURL == "" {
		authURL = DefaultAuthorizationURL
	}
	parsed, err := url.Parse(authURL)
	if err != nil {
		return "", fmt.Errorf("parse authorization URL: %w", err)
	}

	values := parsed.Query()
	values.Set("client_key", c.ClientKey)
	values.Set("response_type", "code")
	values.Set("scope", strings.Join(scopes, ","))
	values.Set("redirect_uri", redirectURI)
	values.Set("state", state)
	if req.DisableAutoAuth != nil {
		if *req.DisableAutoAuth {
			values.Set("disable_auto_auth", "1")
		} else {
			values.Set("disable_auto_auth", "0")
		}
	}
	parsed.RawQuery = values.Encode()
	return parsed.String(), nil
}

// FetchAccessToken exchanges an authorization code for tokens.
func (c *Client) FetchAccessToken(ctx context.Context, code string) (*TokenResponse, error) {
	return c.FetchAccessTokenWithRedirectURI(ctx, code, "")
}

// FetchAccessTokenWithRedirectURI exchanges an authorization code for tokens.
func (c *Client) FetchAccessTokenWithRedirectURI(ctx context.Context, code string, redirectURI string) (*TokenResponse, error) {
	formData := url.Values{}
	formData.Set("client_key", c.ClientKey)
	formData.Set("client_secret", c.ClientSecret)
	formData.Set("code", code)
	formData.Set("grant_type", "authorization_code")
	if redirectURI = strings.TrimSpace(redirectURI); redirectURI == "" {
		redirectURI = strings.TrimSpace(c.RedirectURI)
	}
	if redirectURI != "" {
		formData.Set("redirect_uri", redirectURI)
	}
	return c.postToken(ctx, formData)
}

// RefreshAccessToken refreshes an access token.
func (c *Client) RefreshAccessToken(ctx context.Context, refreshToken string) (*TokenResponse, error) {
	formData := url.Values{}
	formData.Set("client_key", c.ClientKey)
	formData.Set("client_secret", c.ClientSecret)
	formData.Set("grant_type", "refresh_token")
	formData.Set("refresh_token", refreshToken)
	return c.postToken(ctx, formData)
}

// RevokeAccess revokes a user's access token.
func (c *Client) RevokeAccess(ctx context.Context, accessToken string) error {
	endpoint := c.BaseURL + "/v2/oauth/revoke/"

	formData := url.Values{}
	formData.Set("client_key", c.ClientKey)
	formData.Set("client_secret", c.ClientSecret)
	formData.Set("token", accessToken)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(formData.Encode()))
	if err != nil {
		return fmt.Errorf("create revoke request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("send revoke request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("revoke failed: HTTP %d — %s", resp.StatusCode, string(body))
	}
	return nil
}

func (c *Client) postToken(ctx context.Context, formData url.Values) (*TokenResponse, error) {
	endpoint := c.BaseURL + "/v2/oauth/token/"

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(formData.Encode()))
	if err != nil {
		return nil, fmt.Errorf("create token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Cache-Control", "no-cache")

	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("send token request: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read token response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		var errResp TokenErrorResponse
		if err := json.Unmarshal(body, &errResp); err == nil && errResp.Error != "" {
			return nil, fmt.Errorf("TikTok OAuth error: %s — %s (log_id: %s)",
				errResp.Error, errResp.ErrorDescription, errResp.LogID)
		}
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(body))
	}

	var tokenResp TokenResponse
	if err := json.Unmarshal(body, &tokenResp); err != nil {
		return nil, fmt.Errorf("parse token response: %w", err)
	}
	return &tokenResp, nil
}

// TokenFromResponse builds a StoredToken from a TikTok token response.
func TokenFromResponse(resp *TokenResponse, now time.Time) *StoredToken {
	return &StoredToken{
		OpenID:           resp.OpenID,
		AccessToken:      resp.AccessToken,
		AccessExpiresAt:  now.Add(time.Duration(resp.ExpiresIn) * time.Second),
		RefreshToken:     resp.RefreshToken,
		RefreshExpiresAt: now.Add(time.Duration(resp.RefreshExpiresIn) * time.Second),
		Scope:            resp.Scope,
	}
}

// NormalizeScopes trims, de-duplicates, and sorts OAuth scopes.
func NormalizeScopes(scopes []string) []string {
	seen := make(map[string]struct{}, len(scopes))
	normalized := make([]string, 0, len(scopes))
	for _, scope := range scopes {
		scope = strings.TrimSpace(scope)
		if scope == "" {
			continue
		}
		if _, ok := seen[scope]; ok {
			continue
		}
		seen[scope] = struct{}{}
		normalized = append(normalized, scope)
	}
	sort.Strings(normalized)
	return normalized
}
