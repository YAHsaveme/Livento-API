package usecase

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

// HTTPLiveCreditLivenessClient writes last_liveness_at to the 018 meter through usage-service
// POST /internal/v1/live-credits/liveness (P0-FB-020 D8). It has no ledger effect: the route
// only moves the observation forward, and billing uses it as a bound for a lost Runtime.
type HTTPLiveCreditLivenessClient struct {
	baseURL string
	secret  string
	client  *http.Client
}

func NewHTTPLiveCreditLivenessClient(baseURL, secret string, timeout time.Duration) *HTTPLiveCreditLivenessClient {
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	return &HTTPLiveCreditLivenessClient{baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"), secret: strings.TrimSpace(secret), client: &http.Client{Timeout: timeout}}
}

// RecordLiveness implements SupervisorLiveness.
func (c *HTTPLiveCreditLivenessClient) RecordLiveness(ctx context.Context, identity executioncontract.Identity, at time.Time) error {
	if c == nil || c.baseURL == "" || c.secret == "" {
		return fmt.Errorf("%w: live credit liveness client is not configured", domain.ErrLiveCreditUnavailable)
	}
	body, _ := json.Marshal(map[string]any{
		"tenant_id": identity.TenantID, "business_session_id": identity.BusinessSessionID,
		"runtime_session_id": identity.RuntimeSessionID, "generation": identity.Generation,
		"observed_at": at.UTC().Format(time.RFC3339Nano),
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/internal/v1/live-credits/liveness", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("%w: %v", domain.ErrLiveCreditUnavailable, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Livento-Internal-Secret", c.secret)
	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", domain.ErrLiveCreditUnavailable, err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusConflict {
		// 409 stale_generation: usage-service no longer binds this identity; nothing to record.
		return nil
	}
	return fmt.Errorf("%w: usage-service returned %d", domain.ErrLiveCreditUnavailable, resp.StatusCode)
}
