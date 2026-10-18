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

	"github.com/google/uuid"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

// maxLiveCreditGateBody bounds what is read from usage-service; a larger body is treated as unreadable.
const maxLiveCreditGateBody = 1 << 20

// UsageLiveCreditGate implements domain.LiveCreditGate against usage-service's internal go-live check, which runs the
// SAME availability computation as lease issuance (balance minus the upper-bound unsettled accrual of every open
// session minus running leases) and requires enough left for the closing reserve plus a first lease the runtime will
// accept. usage-service owns the threshold, so the two gates cannot drift apart.
// It FAILS CLOSED: an answer that cannot be read is "unavailable", never "eligible".
type UsageLiveCreditGate struct {
	baseURL string
	secret  string
	client  *http.Client
}

func NewUsageLiveCreditGate(baseURL, secret string, timeout time.Duration) *UsageLiveCreditGate {
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	return &UsageLiveCreditGate{
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		secret:  strings.TrimSpace(secret),
		client:  &http.Client{Timeout: timeout},
	}
}

func (g *UsageLiveCreditGate) CanGoLive(ctx context.Context, tenantID string) error {
	if _, err := uuid.Parse(tenantID); err != nil {
		return fmt.Errorf("%w: invalid tenant id", domain.ErrLiveCreditUnavailable)
	}
	if g.baseURL == "" || g.secret == "" {
		return fmt.Errorf("%w: usage-service is not configured", domain.ErrLiveCreditUnavailable)
	}
	endpoint := g.baseURL + "/internal/v1/live-credits/tenants/" + url.PathEscape(tenantID) + "/go-live-check"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return fmt.Errorf("%w: %v", domain.ErrLiveCreditUnavailable, err)
	}
	req.Header.Set("X-Livento-Internal-Secret", g.secret)
	resp, err := g.client.Do(req)
	if err != nil {
		return fmt.Errorf("%w: request failed", domain.ErrLiveCreditUnavailable)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%w: usage-service answered %d", domain.ErrLiveCreditUnavailable, resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxLiveCreditGateBody+1))
	if err != nil || len(raw) > maxLiveCreditGateBody {
		return fmt.Errorf("%w: unreadable answer", domain.ErrLiveCreditUnavailable)
	}
	// usage-service answers with the platform envelope: {"success":true,"data":{...}}.
	var envelope struct {
		Success bool `json:"success"`
		Data    struct {
			Eligible *bool `json:"eligible"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil || !envelope.Success || envelope.Data.Eligible == nil {
		return fmt.Errorf("%w: unreadable answer", domain.ErrLiveCreditUnavailable)
	}
	if !*envelope.Data.Eligible {
		return domain.ErrLiveCreditInsufficient
	}
	return nil
}
