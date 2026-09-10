package usecase

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

const maxBudgetResponseBytes = 128 << 10

type BudgetPolicyClient interface {
	Evaluate(context.Context, domain.BudgetEvaluation) (domain.BudgetDecision, error)
	Release(context.Context, string, string, string) error
}

type HTTPBudgetPolicyClient struct {
	baseURL string
	secret  string
	client  *http.Client
}

func NewHTTPBudgetPolicyClient(baseURL, secret string, timeout time.Duration) *HTTPBudgetPolicyClient {
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	return &HTTPBudgetPolicyClient{
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		secret:  strings.TrimSpace(secret),
		client:  &http.Client{Timeout: timeout},
	}
}

func (c *HTTPBudgetPolicyClient) Evaluate(ctx context.Context, evaluation domain.BudgetEvaluation) (domain.BudgetDecision, error) {
	var decision domain.BudgetDecision
	if err := c.doJSON(ctx, http.MethodPost, "/internal/v1/budget/evaluate", evaluation, &decision); err != nil {
		return domain.BudgetDecision{}, err
	}
	switch decision.Action {
	case domain.BudgetActionAllow, domain.BudgetActionDowngrade, domain.BudgetActionLock:
		return decision, nil
	default:
		return domain.BudgetDecision{}, fmt.Errorf("%w: invalid action %q", domain.ErrBudgetUnavailable, decision.Action)
	}
}

func (c *HTTPBudgetPolicyClient) Release(ctx context.Context, tenantID, requestID, reason string) error {
	path := "/internal/v1/budget/reservations/" + url.PathEscape(requestID) + "/release"
	return c.doJSON(ctx, http.MethodPost, path, map[string]string{"tenant_id": tenantID, "reason": reason}, nil)
}

func (c *HTTPBudgetPolicyClient) doJSON(ctx context.Context, method, path string, payload, destination any) error {
	if c == nil || c.baseURL == "" || c.secret == "" || c.client == nil {
		return fmt.Errorf("%w: budget client is not configured", domain.ErrBudgetUnavailable)
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal budget request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("create budget request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Livento-Internal-Secret", c.secret)
	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", domain.ErrBudgetUnavailable, err)
	}
	defer resp.Body.Close()
	limited := io.LimitReader(resp.Body, maxBudgetResponseBytes)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		message, _ := io.ReadAll(limited)
		return fmt.Errorf("%w: usage-service returned %d: %s", domain.ErrBudgetUnavailable, resp.StatusCode, strings.TrimSpace(string(message)))
	}
	if destination == nil {
		return nil
	}
	var envelope struct {
		Success bool            `json:"success"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.NewDecoder(limited).Decode(&envelope); err != nil {
		return fmt.Errorf("decode budget response: %w", err)
	}
	if !envelope.Success || len(envelope.Data) == 0 {
		return fmt.Errorf("%w: empty budget response", domain.ErrBudgetUnavailable)
	}
	if err := json.Unmarshal(envelope.Data, destination); err != nil {
		return fmt.Errorf("decode budget decision: %w", err)
	}
	return nil
}
