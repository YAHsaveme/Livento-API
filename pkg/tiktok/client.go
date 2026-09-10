package tiktok

import (
	"net/http"
	"time"
)

const DefaultBaseURL = "https://open.tiktokapis.com"
const DefaultAuthorizationURL = "https://www.tiktok.com/v2/auth/authorize/"

// Client is the TikTok Open API HTTP client.
type Client struct {
	ClientKey        string
	ClientSecret     string
	BaseURL          string
	AuthorizationURL string
	RedirectURI      string
	DefaultScopes    []string
	HTTPClient       *http.Client
}

// NewClient creates a TikTok API client.
func NewClient(clientKey, clientSecret string) *Client {
	return &Client{
		ClientKey:        clientKey,
		ClientSecret:     clientSecret,
		BaseURL:          DefaultBaseURL,
		AuthorizationURL: DefaultAuthorizationURL,
		DefaultScopes:    []string{"user.info.basic"},
		HTTPClient: &http.Client{
			Timeout: 30 * time.Second,
		},
	}
}

// ConfigureOAuth sets optional OAuth defaults used by authorization URL builders
// and token exchange.
func (c *Client) ConfigureOAuth(redirectURI string, scopes []string, authorizationURL string) {
	c.RedirectURI = redirectURI
	c.DefaultScopes = NormalizeScopes(scopes)
	if len(c.DefaultScopes) == 0 {
		c.DefaultScopes = []string{"user.info.basic"}
	}
	if authorizationURL != "" {
		c.AuthorizationURL = authorizationURL
	}
	if c.AuthorizationURL == "" {
		c.AuthorizationURL = DefaultAuthorizationURL
	}
}
