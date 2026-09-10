package usecase

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

const maxTTSVoiceProviderResponseBytes = 128 << 10

type TTSVoiceProviderProfile struct {
	ID          string
	TenantID    string
	ProfileKind string
	DisplayName string
}

type TTSVoiceProviderCreateRequest struct {
	DisplayName  string
	Style        string
	Preset       bool
	ReferenceWAV []byte
	// RequestIdentity is a deterministic Livento correlation key. The current
	// AI runtime does not implement provider-side idempotency, so this header is
	// observability only and must never justify replaying an ambiguous clone.
	RequestIdentity string
}

type TTSVoiceProviderClient interface {
	Configured() bool
	CreateProfile(ctx context.Context, tenantID string, req TTSVoiceProviderCreateRequest) (*TTSVoiceProviderProfile, error)
	GetProfile(ctx context.Context, tenantID, providerProfileID string) (*TTSVoiceProviderProfile, error)
	DeleteProfile(ctx context.Context, tenantID, providerProfileID string) error
}

type TTSVoiceProviderError struct {
	StatusCode int
}

func (e *TTSVoiceProviderError) Error() string {
	return fmt.Sprintf("TTS voice provider returned HTTP %d", e.StatusCode)
}

type AIRuntimeTTSVoiceClientOptions struct {
	BaseURL    string
	APIKey     string
	HTTPClient HTTPServiceDoer
	Timeout    time.Duration
}

type AIRuntimeTTSVoiceClient struct {
	baseURL    *url.URL
	apiKey     string
	httpClient HTTPServiceDoer
}

func NewAIRuntimeTTSVoiceClient(opts AIRuntimeTTSVoiceClientOptions) (*AIRuntimeTTSVoiceClient, error) {
	baseURL, err := parseOptionalPipelineURL(opts.BaseURL, "LIVEAVATAR_TTS_BASE_URL")
	if err != nil {
		return nil, err
	}
	client := opts.HTTPClient
	if client == nil {
		timeout := opts.Timeout
		if timeout <= 0 {
			timeout = 30 * time.Second
		}
		client = newLiveAvatarOutboundHTTPClient(timeout)
	}
	return &AIRuntimeTTSVoiceClient{
		baseURL:    baseURL,
		apiKey:     strings.TrimSpace(opts.APIKey),
		httpClient: client,
	}, nil
}

func (c *AIRuntimeTTSVoiceClient) Configured() bool {
	return c != nil && c.baseURL != nil && c.apiKey != "" && c.httpClient != nil
}

func (c *AIRuntimeTTSVoiceClient) CreateProfile(
	ctx context.Context,
	tenantID string,
	req TTSVoiceProviderCreateRequest,
) (*TTSVoiceProviderProfile, error) {
	tenantID = strings.TrimSpace(tenantID)
	if !c.Configured() || tenantID == "" {
		return nil, domain.ErrTTSVoiceProviderUnavailable
	}
	target := joinServiceURL(c.baseURL, "/voices")
	query := target.Query()
	query.Set("display_name", strings.TrimSpace(req.DisplayName))
	query.Set("style", strings.TrimSpace(req.Style))
	query.Set("preset", strconv.FormatBool(req.Preset))
	target.RawQuery = query.Encode()

	body := req.ReferenceWAV
	if req.Preset {
		body = nil
	}
	httpRequest, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("create TTS voice provider request: %w", err)
	}
	httpRequest.Header.Set("Authorization", "Bearer "+c.apiKey)
	httpRequest.Header.Set("X-Tenant-Id", tenantID)
	httpRequest.Header.Set("Accept", "application/json")
	if requestIdentity := validTTSVoiceProviderRequestIdentity(req.RequestIdentity); requestIdentity != "" {
		httpRequest.Header.Set("X-Request-ID", requestIdentity)
	}
	if req.Preset {
		httpRequest.Header.Set("Content-Type", "application/octet-stream")
	} else {
		httpRequest.Header.Set("Content-Type", "audio/wav")
	}

	httpResponse, err := c.httpClient.Do(httpRequest)
	if err != nil {
		return nil, fmt.Errorf("%w: create profile request failed", domain.ErrTTSVoiceProviderUnavailable)
	}
	defer httpResponse.Body.Close()
	limited := io.LimitReader(httpResponse.Body, maxTTSVoiceProviderResponseBytes+1)
	responseBody, err := io.ReadAll(limited)
	if err != nil {
		return nil, fmt.Errorf("%w: read create profile response", domain.ErrTTSVoiceProviderUnavailable)
	}
	if len(responseBody) > maxTTSVoiceProviderResponseBytes {
		return nil, fmt.Errorf("%w: create profile response is too large", domain.ErrTTSVoiceProviderUnavailable)
	}
	if httpResponse.StatusCode < 200 || httpResponse.StatusCode >= 300 {
		return nil, &TTSVoiceProviderError{StatusCode: httpResponse.StatusCode}
	}
	var response struct {
		VoiceProfileID string `json:"voice_profile_id"`
		ProfileKind    string `json:"profile_kind"`
		DisplayName    string `json:"display_name"`
	}
	if err := json.Unmarshal(responseBody, &response); err != nil {
		return nil, fmt.Errorf("%w: decode create profile response", domain.ErrTTSVoiceProviderUnavailable)
	}
	response.VoiceProfileID = strings.TrimSpace(response.VoiceProfileID)
	response.ProfileKind = strings.TrimSpace(response.ProfileKind)
	response.DisplayName = strings.TrimSpace(response.DisplayName)
	if response.VoiceProfileID == "" || len(response.VoiceProfileID) > 256 ||
		(response.ProfileKind != domain.TTSVoiceProfileKindPreset && response.ProfileKind != domain.TTSVoiceProfileKindCloned) {
		return nil, fmt.Errorf("%w: invalid create profile response", domain.ErrTTSVoiceProviderUnavailable)
	}
	return &TTSVoiceProviderProfile{
		ID:          response.VoiceProfileID,
		ProfileKind: response.ProfileKind,
		DisplayName: response.DisplayName,
	}, nil
}

func (c *AIRuntimeTTSVoiceClient) GetProfile(
	ctx context.Context,
	tenantID, providerProfileID string,
) (*TTSVoiceProviderProfile, error) {
	tenantID = strings.TrimSpace(tenantID)
	providerProfileID = strings.TrimSpace(providerProfileID)
	if !c.Configured() || tenantID == "" || providerProfileID == "" {
		return nil, domain.ErrTTSVoiceProviderUnavailable
	}
	target := ttsVoiceProviderProfileURL(c.baseURL, providerProfileID)
	httpRequest, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("create get TTS voice provider request: %w", err)
	}
	httpRequest.Header.Set("Authorization", "Bearer "+c.apiKey)
	httpRequest.Header.Set("X-Tenant-Id", tenantID)
	httpRequest.Header.Set("Accept", "application/json")
	httpResponse, err := c.httpClient.Do(httpRequest)
	if err != nil {
		return nil, fmt.Errorf("%w: get profile request failed", domain.ErrTTSVoiceProviderUnavailable)
	}
	defer httpResponse.Body.Close()
	limited := io.LimitReader(httpResponse.Body, maxTTSVoiceProviderResponseBytes+1)
	responseBody, err := io.ReadAll(limited)
	if err != nil || len(responseBody) > maxTTSVoiceProviderResponseBytes {
		return nil, fmt.Errorf("%w: invalid get profile response", domain.ErrTTSVoiceProviderUnavailable)
	}
	if httpResponse.StatusCode < 200 || httpResponse.StatusCode >= 300 {
		return nil, &TTSVoiceProviderError{StatusCode: httpResponse.StatusCode}
	}
	var response struct {
		VoiceProfileID string `json:"voice_profile_id"`
		TenantID       string `json:"tenant_id"`
		ProfileKind    string `json:"profile_kind"`
		DisplayName    string `json:"display_name"`
	}
	if err := json.Unmarshal(responseBody, &response); err != nil {
		return nil, fmt.Errorf("%w: decode get profile response", domain.ErrTTSVoiceProviderUnavailable)
	}
	response.VoiceProfileID = strings.TrimSpace(response.VoiceProfileID)
	response.TenantID = strings.TrimSpace(response.TenantID)
	response.ProfileKind = strings.TrimSpace(response.ProfileKind)
	response.DisplayName = strings.TrimSpace(response.DisplayName)
	if response.VoiceProfileID != providerProfileID || response.TenantID != tenantID ||
		(response.ProfileKind != domain.TTSVoiceProfileKindPreset && response.ProfileKind != domain.TTSVoiceProfileKindCloned) {
		return nil, fmt.Errorf("%w: inconsistent get profile response", domain.ErrTTSVoiceProviderUnavailable)
	}
	return &TTSVoiceProviderProfile{
		ID: response.VoiceProfileID, TenantID: response.TenantID,
		ProfileKind: response.ProfileKind, DisplayName: response.DisplayName,
	}, nil
}

func (c *AIRuntimeTTSVoiceClient) DeleteProfile(
	ctx context.Context,
	tenantID, providerProfileID string,
) error {
	tenantID = strings.TrimSpace(tenantID)
	providerProfileID = strings.TrimSpace(providerProfileID)
	if !c.Configured() || tenantID == "" || providerProfileID == "" {
		return domain.ErrTTSVoiceProviderUnavailable
	}
	target := ttsVoiceProviderProfileURL(c.baseURL, providerProfileID)
	httpRequest, err := http.NewRequestWithContext(ctx, http.MethodDelete, target.String(), nil)
	if err != nil {
		return fmt.Errorf("create delete TTS voice provider request: %w", err)
	}
	httpRequest.Header.Set("Authorization", "Bearer "+c.apiKey)
	httpRequest.Header.Set("X-Tenant-Id", tenantID)
	httpRequest.Header.Set("Accept", "application/json")
	httpResponse, err := c.httpClient.Do(httpRequest)
	if err != nil {
		return fmt.Errorf("%w: delete profile request failed", domain.ErrTTSVoiceProviderUnavailable)
	}
	defer httpResponse.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(httpResponse.Body, maxTTSVoiceProviderResponseBytes))
	if httpResponse.StatusCode == http.StatusNotFound {
		return nil
	}
	if httpResponse.StatusCode < 200 || httpResponse.StatusCode >= 300 {
		return &TTSVoiceProviderError{StatusCode: httpResponse.StatusCode}
	}
	return nil
}

func ttsVoiceProviderProfileURL(baseURL *url.URL, providerProfileID string) *url.URL {
	target := joinServiceURL(baseURL, "/voices")
	baseEscapedPath := target.EscapedPath()
	target.Path = strings.TrimRight(target.Path, "/") + "/" + providerProfileID
	target.RawPath = strings.TrimRight(baseEscapedPath, "/") + "/" + url.PathEscape(providerProfileID)
	return target
}

func validTTSVoiceProviderRequestIdentity(value string) string {
	value = strings.TrimSpace(value)
	if len(value) != 64 {
		return ""
	}
	for _, char := range value {
		if !((char >= 'a' && char <= 'f') || (char >= '0' && char <= '9')) {
			return ""
		}
	}
	return value
}

var _ TTSVoiceProviderClient = (*AIRuntimeTTSVoiceClient)(nil)
var _ error = (*TTSVoiceProviderError)(nil)
