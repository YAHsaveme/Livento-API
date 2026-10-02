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

type aiRuntimeProbeClient struct {
	baseURL *url.URL
	secret  string
	client  *http.Client
}

// NewAIRuntimeProbeClient asks ai-connector for a fresh, detached Runtime read at
// owner end time. Nil (fail closed) without a valid URL and secret.
func NewAIRuntimeProbeClient(baseURL, secret string, timeout time.Duration) domain.ExecutionProber {
	parsed, err := url.Parse(strings.TrimRight(strings.TrimSpace(baseURL), "/"))
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") || strings.TrimSpace(secret) == "" {
		return nil
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	return &aiRuntimeProbeClient{baseURL: parsed, secret: strings.TrimSpace(secret), client: &http.Client{Timeout: timeout}}
}

func (c *aiRuntimeProbeClient) ProbeExecution(ctx context.Context, tenantID, streamSessionID string) (string, error) {
	endpoint := *c.baseURL
	endpoint.Path = strings.TrimRight(endpoint.Path, "/") + "/internal/v1/ai-runtime/sessions/" +
		url.PathEscape(strings.TrimSpace(tenantID)) + "/" + url.PathEscape(strings.TrimSpace(streamSessionID)) + "/execution-probe"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("X-Livento-Internal-Secret", c.secret)
	resp, err := c.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("probe AI runtime execution: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
		return "", fmt.Errorf("probe AI runtime execution: upstream status %d", resp.StatusCode)
	}
	var payload struct {
		Data struct {
			State string `json:"state"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<10)).Decode(&payload); err != nil {
		return "", err
	}
	return payload.Data.State, nil
}
