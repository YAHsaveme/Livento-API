package twitchapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	defaultHelixBaseURL = "https://api.twitch.tv/helix"
	defaultTokenURL     = "https://id.twitch.tv/oauth2/token"
	chatMessageType     = "channel.chat.message"
	chatMessageVersion  = "1"
	maxProviderBody     = 1 << 20
)

var (
	ErrNotConfigured = errors.New("Twitch EventSub client is not configured")
	ErrNotFound      = errors.New("Twitch EventSub subscription not found")
)

type Config struct {
	ClientID       string
	ClientSecret   string
	EventSubSecret string
	CallbackURL    string
	BotUserID      string
	HelixBaseURL   string
	TokenURL       string
	HTTPClient     *http.Client
}

type Subscription struct {
	ID        string            `json:"id"`
	Status    string            `json:"status"`
	Type      string            `json:"type"`
	Version   string            `json:"version"`
	Condition map[string]string `json:"condition"`
	CreatedAt time.Time         `json:"created_at"`
}

type Client struct {
	clientID       string
	clientSecret   string
	eventSubSecret string
	callbackURL    string
	botUserID      string
	helixBaseURL   string
	tokenURL       string
	httpClient     *http.Client

	tokenMu        sync.Mutex
	accessToken    string
	tokenExpiresAt time.Time
}

func NewClient(cfg Config) (*Client, error) {
	cfg.ClientID = strings.TrimSpace(cfg.ClientID)
	cfg.ClientSecret = strings.TrimSpace(cfg.ClientSecret)
	cfg.EventSubSecret = strings.TrimSpace(cfg.EventSubSecret)
	cfg.CallbackURL = strings.TrimSpace(cfg.CallbackURL)
	if cfg.ClientID == "" || cfg.ClientSecret == "" || cfg.EventSubSecret == "" || cfg.CallbackURL == "" {
		return nil, ErrNotConfigured
	}
	if len(cfg.EventSubSecret) < 10 || len(cfg.EventSubSecret) > 100 {
		return nil, fmt.Errorf("%w: EventSub secret must contain 10 to 100 ASCII characters", ErrNotConfigured)
	}
	for _, character := range cfg.EventSubSecret {
		if character > 127 {
			return nil, fmt.Errorf("%w: EventSub secret must be ASCII", ErrNotConfigured)
		}
	}
	callbackURL, err := url.Parse(cfg.CallbackURL)
	if err != nil || !strings.EqualFold(callbackURL.Scheme, "https") || callbackURL.Hostname() == "" {
		return nil, fmt.Errorf("%w: callback URL must be an absolute HTTPS URL", ErrNotConfigured)
	}
	if callbackURL.Port() != "" && callbackURL.Port() != "443" {
		return nil, fmt.Errorf("%w: callback URL must use port 443", ErrNotConfigured)
	}

	helixBaseURL := strings.TrimRight(strings.TrimSpace(cfg.HelixBaseURL), "/")
	if helixBaseURL == "" {
		helixBaseURL = defaultHelixBaseURL
	}
	tokenURL := strings.TrimSpace(cfg.TokenURL)
	if tokenURL == "" {
		tokenURL = defaultTokenURL
	}
	if _, err := url.ParseRequestURI(helixBaseURL); err != nil {
		return nil, fmt.Errorf("invalid Twitch Helix base URL: %w", err)
	}
	if _, err := url.ParseRequestURI(tokenURL); err != nil {
		return nil, fmt.Errorf("invalid Twitch token URL: %w", err)
	}
	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 10 * time.Second}
	}
	return &Client{
		clientID:       cfg.ClientID,
		clientSecret:   cfg.ClientSecret,
		eventSubSecret: cfg.EventSubSecret,
		callbackURL:    cfg.CallbackURL,
		botUserID:      strings.TrimSpace(cfg.BotUserID),
		helixBaseURL:   helixBaseURL,
		tokenURL:       tokenURL,
		httpClient:     httpClient,
	}, nil
}

func (c *Client) CreateChatSubscription(ctx context.Context, broadcasterUserID string) (*Subscription, error) {
	broadcasterUserID = strings.TrimSpace(broadcasterUserID)
	if broadcasterUserID == "" {
		return nil, errors.New("Twitch broadcaster user ID is required")
	}
	chatUserID := c.botUserID
	if chatUserID == "" {
		chatUserID = broadcasterUserID
	}
	payload := map[string]any{
		"type":    chatMessageType,
		"version": chatMessageVersion,
		"condition": map[string]string{
			"broadcaster_user_id": broadcasterUserID,
			"user_id":             chatUserID,
		},
		"transport": map[string]string{
			"method":   "webhook",
			"callback": c.callbackURL,
			"secret":   c.eventSubSecret,
		},
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	token, err := c.appAccessToken(ctx)
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.helixBaseURL+"/eventsub/subscriptions", bytes.NewReader(encoded))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Client-Id", c.clientID)
	request.Header.Set("Content-Type", "application/json")
	response, err := c.httpClient.Do(request)
	if err != nil {
		return nil, fmt.Errorf("create Twitch EventSub subscription: %w", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxProviderBody))
	if err != nil {
		return nil, fmt.Errorf("read Twitch EventSub response: %w", err)
	}
	if response.StatusCode != http.StatusAccepted && response.StatusCode != http.StatusConflict {
		return nil, providerError("create Twitch EventSub subscription", response.StatusCode, body)
	}
	var envelope struct {
		Data []Subscription `json:"data"`
		ID   string         `json:"id"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil, fmt.Errorf("decode Twitch EventSub response: %w", err)
	}
	if len(envelope.Data) > 0 && strings.TrimSpace(envelope.Data[0].ID) != "" {
		return &envelope.Data[0], nil
	}
	if response.StatusCode == http.StatusConflict && strings.TrimSpace(envelope.ID) != "" {
		return c.GetSubscription(ctx, envelope.ID)
	}
	return nil, errors.New("Twitch EventSub response did not contain a subscription ID")
}

func (c *Client) GetSubscription(ctx context.Context, subscriptionID string) (*Subscription, error) {
	subscriptionID = strings.TrimSpace(subscriptionID)
	if subscriptionID == "" {
		return nil, ErrNotFound
	}
	token, err := c.appAccessToken(ctx)
	if err != nil {
		return nil, err
	}
	endpoint, _ := url.Parse(c.helixBaseURL + "/eventsub/subscriptions")
	query := endpoint.Query()
	query.Set("id", subscriptionID)
	endpoint.RawQuery = query.Encode()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Client-Id", c.clientID)
	response, err := c.httpClient.Do(request)
	if err != nil {
		return nil, fmt.Errorf("get Twitch EventSub subscription: %w", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxProviderBody))
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		return nil, providerError("get Twitch EventSub subscription", response.StatusCode, body)
	}
	var envelope struct {
		Data []Subscription `json:"data"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil, fmt.Errorf("decode Twitch EventSub response: %w", err)
	}
	if len(envelope.Data) == 0 {
		return nil, ErrNotFound
	}
	return &envelope.Data[0], nil
}

func (c *Client) appAccessToken(ctx context.Context) (string, error) {
	c.tokenMu.Lock()
	defer c.tokenMu.Unlock()
	if c.accessToken != "" && time.Now().UTC().Add(time.Minute).Before(c.tokenExpiresAt) {
		return c.accessToken, nil
	}
	form := url.Values{
		"client_id":     {c.clientID},
		"client_secret": {c.clientSecret},
		"grant_type":    {"client_credentials"},
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := c.httpClient.Do(request)
	if err != nil {
		return "", fmt.Errorf("request Twitch app access token: %w", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxProviderBody))
	if err != nil {
		return "", err
	}
	if response.StatusCode != http.StatusOK {
		return "", providerError("request Twitch app access token", response.StatusCode, body)
	}
	var tokenResponse struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &tokenResponse); err != nil {
		return "", fmt.Errorf("decode Twitch app access token: %w", err)
	}
	if strings.TrimSpace(tokenResponse.AccessToken) == "" || tokenResponse.ExpiresIn <= 0 {
		return "", errors.New("Twitch token response is incomplete")
	}
	c.accessToken = strings.TrimSpace(tokenResponse.AccessToken)
	c.tokenExpiresAt = time.Now().UTC().Add(time.Duration(tokenResponse.ExpiresIn) * time.Second)
	return c.accessToken, nil
}

func providerError(operation string, statusCode int, body []byte) error {
	var response struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(body, &response)
	message := strings.TrimSpace(response.Message)
	if message == "" {
		message = strings.TrimSpace(response.Error)
	}
	if len(message) > 300 {
		message = message[:300]
	}
	if message == "" {
		return fmt.Errorf("%s: Twitch returned HTTP %d", operation, statusCode)
	}
	return fmt.Errorf("%s: Twitch returned HTTP %d: %s", operation, statusCode, message)
}
