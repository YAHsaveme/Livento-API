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

const maxAIRuntimeMediaResponseBytes = 1 << 20

type aiRuntimeMediaSourceClient struct {
	baseURL *url.URL
	secret  string
	client  *http.Client
}

func NewAIRuntimeMediaSourceClient(baseURL, secret string, timeout time.Duration) domain.AIRuntimeMediaSourceResolver {
	parsed, err := url.Parse(strings.TrimRight(strings.TrimSpace(baseURL), "/"))
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") || strings.TrimSpace(secret) == "" {
		return nil
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	return &aiRuntimeMediaSourceClient{
		baseURL: parsed,
		secret:  strings.TrimSpace(secret),
		client:  &http.Client{Timeout: timeout},
	}
}

func (c *aiRuntimeMediaSourceClient) ResolveMediaSources(ctx context.Context, tenantID, streamSessionID string) ([]domain.StudioLayoutMediaSource, error) {
	if c == nil || c.baseURL == nil || strings.TrimSpace(tenantID) == "" || strings.TrimSpace(streamSessionID) == "" {
		return nil, domain.ErrStudioLayoutUnavailable
	}
	endpoint := *c.baseURL
	endpoint.Path = strings.TrimRight(endpoint.Path, "/") + "/internal/v1/ai-runtime/sessions/" +
		url.PathEscape(strings.TrimSpace(tenantID)) + "/" + url.PathEscape(strings.TrimSpace(streamSessionID)) + "/media-sources"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("build AI runtime media request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Livento-Internal-Secret", c.secret)
	response, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("resolve AI runtime media sources: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4<<10))
		return nil, fmt.Errorf("resolve AI runtime media sources: upstream status %d", response.StatusCode)
	}
	var payload struct {
		Success bool `json:"success"`
		Data    struct {
			Sources []domain.StudioLayoutMediaSource `json:"sources"`
		} `json:"data"`
	}
	decoder := json.NewDecoder(io.LimitReader(response.Body, maxAIRuntimeMediaResponseBytes))
	if err := decoder.Decode(&payload); err != nil {
		return nil, fmt.Errorf("decode AI runtime media sources: %w", err)
	}
	if !payload.Success || len(payload.Data.Sources) < 1 || len(payload.Data.Sources) > 4 {
		return nil, fmt.Errorf("resolve AI runtime media sources: invalid source count")
	}
	seenPositions := make(map[int]struct{}, len(payload.Data.Sources))
	for index := range payload.Data.Sources {
		source := &payload.Data.Sources[index]
		source.AIHostID = strings.TrimSpace(source.AIHostID)
		source.LiveKitURL = strings.TrimSpace(source.LiveKitURL)
		source.Token = strings.TrimSpace(source.Token)
		mediaURL, parseErr := url.Parse(source.LiveKitURL)
		if source.AIHostID == "" || source.Token == "" || parseErr != nil || mediaURL.Host == "" ||
			(mediaURL.Scheme != "ws" && mediaURL.Scheme != "wss" && mediaURL.Scheme != "http" && mediaURL.Scheme != "https") ||
			(source.Role != domain.StreamCastRolePrimary && source.Role != domain.StreamCastRoleCohost) || source.Position < 0 {
			return nil, fmt.Errorf("resolve AI runtime media sources: invalid source contract")
		}
		if _, duplicate := seenPositions[source.Position]; duplicate {
			return nil, fmt.Errorf("resolve AI runtime media sources: duplicate source position")
		}
		seenPositions[source.Position] = struct{}{}
	}
	return payload.Data.Sources, nil
}
