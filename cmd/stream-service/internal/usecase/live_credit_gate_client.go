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

// DefaultLiveCreditGoLiveMinMS is the usable balance below which a Live is refused before anything is published:
// the closing reserve (2 min) plus one lease (1 min), the same floor the Live Credit lease gate applies later.
const DefaultLiveCreditGoLiveMinMS = int64(3 * 60 * 1000)

// UsageLiveCreditGate implements domain.LiveCreditGate against usage-service's internal tenant summary.
// It FAILS CLOSED: a summary that cannot be read is "unavailable", never "enough".
type UsageLiveCreditGate struct {
	baseURL string
	secret  string
	minMS   int64
	client  *http.Client
}

func NewUsageLiveCreditGate(baseURL, secret string, minMS int64, timeout time.Duration) *UsageLiveCreditGate {
	if minMS <= 0 {
		minMS = DefaultLiveCreditGoLiveMinMS
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	return &UsageLiveCreditGate{
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		secret:  strings.TrimSpace(secret),
		minMS:   minMS,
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
	endpoint := g.baseURL + "/internal/v1/live-credits/tenants/" + url.PathEscape(tenantID) + "/summary"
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
	var summary struct {
		BalanceMS     *int64 `json:"balance_ms"`
		OutstandingMS int64  `json:"outstanding_lease_ms"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&summary); err != nil || summary.BalanceMS == nil {
		return fmt.Errorf("%w: unreadable summary", domain.ErrLiveCreditUnavailable)
	}
	// Credit already promised to a running lease is not available to a new Live.
	if available := *summary.BalanceMS - summary.OutstandingMS; available < g.minMS {
		return domain.ErrLiveCreditInsufficient
	}
	return nil
}
