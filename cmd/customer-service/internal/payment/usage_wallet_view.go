package payment

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"time"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

const walletViewMaxLots = 5

var _ domain.WalletReader = (*UsageCreditClient)(nil)

type walletLotWire struct {
	Remaining   int64      `json:"remaining"`
	RemainingMS int64      `json:"remaining_ms"`
	AvailableAt time.Time  `json:"available_at"`
	ExpiresAt   *time.Time `json:"expires_at"`
}

// WalletView reads live minutes (GET /internal/v1/live-credits/tenants/{id}/summary) and photo/video units
// (GET /internal/v1/unit-wallet/tenants/{id}/summary) from usage-service. Any failure, unexpected status or
// undecodable body is ErrUnitsUnavailable: the caller must never see zeros for an unreachable wallet.
func (c *UsageCreditClient) WalletView(ctx context.Context, tenantID string) (domain.WalletView, error) {
	if !c.Configured() {
		return domain.WalletView{}, domain.ErrUnitsUnavailable
	}
	now := time.Now().UTC()
	var live struct {
		BalanceMS *int64          `json:"balance_ms"`
		Lots      []walletLotWire `json:"lots"`
	}
	if err := c.getData(ctx, "/internal/v1/live-credits/tenants/"+url.PathEscape(tenantID)+"/summary", &live); err != nil || live.BalanceMS == nil {
		return domain.WalletView{}, fmt.Errorf("%w: live minutes: %v", domain.ErrUnitsUnavailable, err)
	}
	var units map[string]*struct {
		Balance *int64          `json:"balance"`
		Lots    []walletLotWire `json:"lots"`
	}
	if err := c.getData(ctx, "/internal/v1/unit-wallet/tenants/"+url.PathEscape(tenantID)+"/summary", &units); err != nil ||
		units["photo"] == nil || units["video"] == nil || units["photo"].Balance == nil || units["video"].Balance == nil {
		return domain.WalletView{}, fmt.Errorf("%w: unit summary: %v", domain.ErrUnitsUnavailable, err)
	}
	return domain.WalletView{
		// Eligibility and expiry are decided on the raw amounts (ms for live time); only the display rounds, up to whole minutes.
		LiveMinutes: walletKind(minutesUp(*live.BalanceMS), live.Lots, now, func(l walletLotWire) int64 { return l.RemainingMS }, minutesUp),
		PhotoUnits:  walletKind(max(*units["photo"].Balance, 0), units["photo"].Lots, now, func(l walletLotWire) int64 { return l.Remaining }, nil),
		VideoUnits:  walletKind(max(*units["video"].Balance, 0), units["video"].Lots, now, func(l walletLotWire) int64 { return l.Remaining }, nil),
	}, nil
}

// minutesUp rounds a positive amount of milliseconds up to whole minutes (a sub-minute remainder shows as 1); <= 0 is 0.
func minutesUp(ms int64) int64 {
	if ms <= 0 {
		return 0
	}
	return (ms + 59999) / 60000
}

// walletKind keeps the spendable non-empty lots, soonest expiry first (no expiry last), at most walletViewMaxLots.
func walletKind(remaining int64, lots []walletLotWire, now time.Time, amount func(walletLotWire) int64, display func(int64) int64) domain.WalletKindView {
	shown := func(v int64) int64 {
		if display != nil {
			return display(v)
		}
		return v
	}
	view := domain.WalletKindView{Remaining: remaining, Lots: []domain.WalletLotView{}}
	live := []walletLotWire{}
	for _, l := range lots {
		if amount(l) > 0 && !l.AvailableAt.After(now) && (l.ExpiresAt == nil || l.ExpiresAt.After(now)) {
			live = append(live, l)
		}
	}
	sort.SliceStable(live, func(i, j int) bool {
		a, b := live[i].ExpiresAt, live[j].ExpiresAt
		switch {
		case a == nil:
			return false
		case b == nil:
			return true
		}
		return a.Before(*b)
	})
	for _, l := range live {
		if view.NearestExpiresAt == nil && l.ExpiresAt != nil {
			view.NearestExpiresAt = l.ExpiresAt
		}
		if len(view.Lots) < walletViewMaxLots {
			view.Lots = append(view.Lots, domain.WalletLotView{Remaining: shown(amount(l)), ExpiresAt: l.ExpiresAt})
		}
	}
	return view
}

// getData GETs an internal usage-service route and decodes the `data` of its envelope into dst.
func (c *UsageCreditClient) getData(ctx context.Context, path string, dst any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Livento-Internal-Secret", c.secret)
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("usage-service answered HTTP %d", resp.StatusCode)
	}
	var env struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(data, &env); err != nil || len(env.Data) == 0 || string(env.Data) == "null" {
		return fmt.Errorf("usage-service answer is not understood")
	}
	return json.Unmarshal(env.Data, dst)
}
