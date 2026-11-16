package usecase

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

type aiRuntimeOverlayClient struct {
	baseURL *url.URL
	secret  string
	client  *http.Client
}

func NewAIRuntimeOverlayClient(baseURL, secret string, timeout time.Duration) domain.AIRuntimeOverlayResolver {
	parsed, err := url.Parse(strings.TrimRight(strings.TrimSpace(baseURL), "/"))
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") || strings.TrimSpace(secret) == "" {
		return nil
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	return &aiRuntimeOverlayClient{baseURL: parsed, secret: strings.TrimSpace(secret), client: &http.Client{Timeout: timeout}}
}

func (c *aiRuntimeOverlayClient) ResolveOverlay(ctx context.Context, tenantID, streamSessionID string) (domain.StudioOverlayState, error) {
	if c == nil || strings.TrimSpace(tenantID) == "" || strings.TrimSpace(streamSessionID) == "" {
		return domain.StudioOverlayState{}, domain.ErrStudioLayoutUnavailable
	}
	endpoint := *c.baseURL
	endpoint.Path = strings.TrimRight(endpoint.Path, "/") + "/internal/v1/ai-runtime/sessions/" +
		url.PathEscape(strings.TrimSpace(tenantID)) + "/" + url.PathEscape(strings.TrimSpace(streamSessionID)) + "/overlay"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return domain.StudioOverlayState{}, fmt.Errorf("build AI runtime overlay request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Livento-Internal-Secret", c.secret)
	response, err := c.client.Do(req)
	if err != nil {
		return domain.StudioOverlayState{}, fmt.Errorf("resolve AI runtime overlay: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4<<10))
		return domain.StudioOverlayState{}, fmt.Errorf("resolve AI runtime overlay: upstream status %d", response.StatusCode)
	}
	var payload struct {
		Success bool `json:"success"`
		Data    struct {
			Enabled bool    `json:"enabled"`
			Code    *string `json:"code"`
			Seq     int64   `json:"seq"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 4<<10)).Decode(&payload); err != nil || !payload.Success {
		return domain.StudioOverlayState{}, fmt.Errorf("decode AI runtime overlay: invalid response")
	}
	state := domain.StudioOverlayState{Enabled: payload.Data.Enabled, Seq: payload.Data.Seq}
	if payload.Data.Code != nil {
		state.Code = strings.TrimSpace(*payload.Data.Code)
	}
	return state, nil
}
