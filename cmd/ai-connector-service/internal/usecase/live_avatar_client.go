package usecase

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
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

const defaultLiveAvatarAPIBaseURL = "https://api.liveavatar.com"

type LiveAvatarProvider interface {
	CreateSessionToken(ctx context.Context, req LiveAvatarProviderSessionRequest) (string, error)
	StartSession(ctx context.Context, sessionToken string) (LiveAvatarProviderSessionStart, error)
	StopSession(ctx context.Context, providerSessionID, reason string) error
}

type LiveAvatarProviderSessionRequest struct {
	AvatarID string
	Sandbox  bool
	Quality  string
	Encoding string
}

type LiveAvatarProviderSessionStart struct {
	SessionID          string
	LiveKitURL         string
	LiveKitClientToken string
	LiveKitAgentToken  string
	WebSocketURL       string
	MaxDurationSeconds int
}

type LiveAvatarProviderError struct {
	StatusCode int
	Message    string
}

func (e *LiveAvatarProviderError) Error() string {
	if e == nil {
		return "LiveAvatar request failed"
	}
	if e.Message == "" {
		return fmt.Sprintf("LiveAvatar returned HTTP %d", e.StatusCode)
	}
	return fmt.Sprintf("LiveAvatar returned HTTP %d: %s", e.StatusCode, e.Message)
}

type LiveAvatarClientOptions struct {
	BaseURL    string
	APIKey     string
	HTTPClient *http.Client
	Timeout    time.Duration
}

type HTTPServiceDoer interface {
	Do(*http.Request) (*http.Response, error)
}

type LiveAvatarClient struct {
	baseURL    *url.URL
	apiKey     string
	httpClient HTTPServiceDoer
}

func NewLiveAvatarClient(opts LiveAvatarClientOptions) (*LiveAvatarClient, error) {
	baseURL := strings.TrimSpace(opts.BaseURL)
	if baseURL == "" {
		baseURL = defaultLiveAvatarAPIBaseURL
	}
	parsed, err := url.Parse(baseURL)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return nil, fmt.Errorf("%w: LIVEAVATAR_API_BASE_URL must be an absolute URL", domain.ErrLiveAvatarNotConfigured)
	}
	if parsed.Scheme != "https" && !isLoopbackHost(parsed.Hostname()) {
		return nil, fmt.Errorf("%w: LiveAvatar API requires HTTPS", domain.ErrLiveAvatarNotConfigured)
	}
	if strings.TrimSpace(opts.APIKey) == "" {
		return nil, fmt.Errorf("%w: LIVEAVATAR_API_KEY is required", domain.ErrLiveAvatarNotConfigured)
	}
	client := opts.HTTPClient
	if client == nil {
		timeout := opts.Timeout
		if timeout <= 0 {
			timeout = 20 * time.Second
		}
		client = newLiveAvatarOutboundHTTPClient(timeout)
	}
	return &LiveAvatarClient{
		baseURL:    parsed,
		apiKey:     strings.TrimSpace(opts.APIKey),
		httpClient: client,
	}, nil
}

func (c *LiveAvatarClient) CreateSessionToken(
	ctx context.Context,
	req LiveAvatarProviderSessionRequest,
) (string, error) {
	payload := map[string]any{
		"mode":       domain.LiveAvatarModeLite,
		"avatar_id":  strings.TrimSpace(req.AvatarID),
		"is_sandbox": req.Sandbox,
		"video_settings": map[string]any{
			"quality":  normalizeLiveAvatarQuality(req.Quality),
			"encoding": normalizeLiveAvatarEncoding(req.Encoding),
		},
	}
	var envelope struct {
		Data struct {
			SessionToken string `json:"session_token"`
		} `json:"data"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/v1/sessions/token", payload, &envelope, c.apiKey, false); err != nil {
		return "", err
	}
	token := strings.TrimSpace(envelope.Data.SessionToken)
	if token == "" {
		return "", errors.New("LiveAvatar token response omitted session_token")
	}
	return token, nil
}

func (c *LiveAvatarClient) StartSession(
	ctx context.Context,
	sessionToken string,
) (LiveAvatarProviderSessionStart, error) {
	var envelope struct {
		Data struct {
			SessionID          string `json:"session_id"`
			LiveKitURL         string `json:"livekit_url"`
			LiveKitClientToken string `json:"livekit_client_token"`
			LiveKitAgentToken  string `json:"livekit_agent_token"`
			WebSocketURL       string `json:"ws_url"`
			MaxDurationSeconds int    `json:"max_session_duration"`
		} `json:"data"`
	}
	if strings.TrimSpace(sessionToken) == "" {
		return LiveAvatarProviderSessionStart{}, errors.New("LiveAvatar session token is required")
	}
	if err := c.doJSON(ctx, http.MethodPost, "/v1/sessions/start", nil, &envelope, sessionToken, true); err != nil {
		return LiveAvatarProviderSessionStart{}, err
	}
	result := LiveAvatarProviderSessionStart{
		SessionID:          strings.TrimSpace(envelope.Data.SessionID),
		LiveKitURL:         strings.TrimSpace(envelope.Data.LiveKitURL),
		LiveKitClientToken: strings.TrimSpace(envelope.Data.LiveKitClientToken),
		LiveKitAgentToken:  strings.TrimSpace(envelope.Data.LiveKitAgentToken),
		WebSocketURL:       strings.TrimSpace(envelope.Data.WebSocketURL),
		MaxDurationSeconds: envelope.Data.MaxDurationSeconds,
	}
	if result.SessionID == "" || result.LiveKitURL == "" ||
		result.LiveKitClientToken == "" || result.WebSocketURL == "" {
		return LiveAvatarProviderSessionStart{}, errors.New("LiveAvatar start response omitted required transport fields")
	}
	return result, nil
}

func (c *LiveAvatarClient) StopSession(ctx context.Context, providerSessionID, reason string) error {
	if strings.TrimSpace(providerSessionID) == "" {
		return nil
	}
	if strings.TrimSpace(reason) == "" {
		reason = "USER_CLOSED"
	}
	var envelope struct {
		Code int `json:"code"`
	}
	return c.doJSON(ctx, http.MethodPost, "/v1/sessions/stop", map[string]any{
		"session_id": strings.TrimSpace(providerSessionID),
		"reason":     strings.TrimSpace(reason),
	}, &envelope, c.apiKey, false)
}

func (c *LiveAvatarClient) doJSON(
	ctx context.Context,
	method, path string,
	body any,
	dst any,
	credential string,
	bearer bool,
) error {
	target := joinServiceURL(c.baseURL, path)
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encode LiveAvatar request: %w", err)
		}
		reader = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(ctx, method, target.String(), reader)
	if err != nil {
		return fmt.Errorf("create LiveAvatar request: %w", err)
	}
	request.Header.Set("Accept", "application/json")
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if bearer {
		request.Header.Set("Authorization", "Bearer "+credential)
	} else {
		request.Header.Set("X-API-KEY", credential)
	}

	response, err := c.httpClient.Do(request)
	if err != nil {
		return fmt.Errorf("call LiveAvatar: %w", err)
	}
	defer response.Body.Close()
	responseBody, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("read LiveAvatar response: %w", err)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return newLiveAvatarProviderError(response.StatusCode, responseBody)
	}
	if dst == nil || len(bytes.TrimSpace(responseBody)) == 0 {
		return nil
	}
	if err := json.Unmarshal(responseBody, dst); err != nil {
		return errors.New("decode LiveAvatar response")
	}
	return nil
}

func newLiveAvatarProviderError(status int, body []byte) error {
	var envelope struct {
		Message string `json:"message"`
		Error   string `json:"error"`
	}
	_ = json.Unmarshal(body, &envelope)
	message := strings.TrimSpace(envelope.Message)
	if message == "" {
		message = strings.TrimSpace(envelope.Error)
	}
	if len(message) > 512 {
		message = message[:512]
	}
	return &LiveAvatarProviderError{StatusCode: status, Message: message}
}

func normalizeLiveAvatarQuality(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "low", "medium", "high":
		return strings.ToLower(strings.TrimSpace(value))
	default:
		return "high"
	}
}

func normalizeLiveAvatarEncoding(value string) string {
	switch strings.ToUpper(strings.TrimSpace(value)) {
	case "H264", "VP8":
		return strings.ToUpper(strings.TrimSpace(value))
	default:
		return "H264"
	}
}

func isLoopbackHost(host string) bool {
	switch strings.ToLower(strings.TrimSpace(host)) {
	case "localhost", "127.0.0.1", "::1":
		return true
	default:
		return false
	}
}

func joinServiceURL(base *url.URL, path string) *url.URL {
	target := *base
	target.Path = strings.TrimRight(base.Path, "/") + "/" + strings.TrimLeft(path, "/")
	target.RawPath = ""
	target.RawQuery = ""
	target.Fragment = ""
	return &target
}

func newLiveAvatarOutboundHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		// Provider redirects are not part of the API contract. Refusing them
		// prevents Authorization/X-API-KEY credentials from crossing origins.
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}
