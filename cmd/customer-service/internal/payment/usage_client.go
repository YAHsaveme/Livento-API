package payment

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

// UsageCreditClient delivers a purchased Live Credit grant to usage-service
// (POST /internal/v1/live-credits/grants, X-Livento-Internal-Secret). The grant key and payload come
// frozen from the order, so a retry is an idempotent replay on the usage side.
type UsageCreditClient struct {
	baseURL string
	secret  string
	client  *http.Client
}

func NewUsageCreditClient(baseURL, secret string, timeout time.Duration) *UsageCreditClient {
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	return &UsageCreditClient{baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"), secret: strings.TrimSpace(secret), client: &http.Client{Timeout: timeout, CheckRedirect: noRedirect}}
}

// Configured reports whether the client can be used (URL and secret present).
func (c *UsageCreditClient) Configured() bool { return c.baseURL != "" && c.secret != "" }

type usageGrantBody struct {
	AvailableAt *time.Time `json:"available_at,omitempty"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
	TenantID    string     `json:"tenant_id"`
	AmountMS    int64      `json:"amount_ms"`
	ActorID     string     `json:"actor_id"`
	Reason      string     `json:"reason"`
	GrantKey    string     `json:"grant_key"`
	BasisSource string     `json:"basis_source"`
	BasisRef    string     `json:"basis_ref"`
}

func (c *UsageCreditClient) Grant(ctx context.Context, request domain.CreditGrantRequest) (bool, error) {
	if !c.Configured() {
		return false, errors.New("usage credit client is not configured")
	}
	body, err := json.Marshal(usageGrantBody{
		TenantID: request.TenantID, AmountMS: request.AmountMS, ActorID: request.Actor, Reason: request.Reason,
		AvailableAt: request.AvailableAt, ExpiresAt: request.ExpiresAt, GrantKey: request.Key, BasisSource: "purchase", BasisRef: request.OrderID,
	})
	if err != nil {
		return false, err
	}
	return c.postGrant(ctx, "/internal/v1/live-credits/grants", body)
}

// postGrant posts one grant body to a usage-service internal route.
func (c *UsageCreditClient) postGrant(ctx context.Context, path string, body []byte) (bool, error) {
	httpRequest, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	httpRequest.Header.Set("Content-Type", "application/json")
	httpRequest.Header.Set("X-Livento-Internal-Secret", c.secret)
	response, err := c.client.Do(httpRequest)
	if err != nil {
		return false, fmt.Errorf("credit grant request: %w", err)
	}
	defer response.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(response.Body, 16<<10))
	if response.StatusCode != http.StatusOK {
		return false, fmt.Errorf("usage-service answered HTTP %d", response.StatusCode)
	}
	// HTTP 200 is the contract: the grant is recorded (or replayed). The replayed flag is advisory
	// and may sit inside the service's response envelope, so a body that does not decode is not an error.
	var reply struct {
		Replayed bool `json:"replayed"`
		Data     struct {
			Replayed bool `json:"replayed"`
		} `json:"data"`
	}
	_ = json.Unmarshal(data, &reply)
	return reply.Replayed || reply.Data.Replayed, nil
}

type usageWalletGrantBody struct {
	AvailableAt *time.Time `json:"available_at,omitempty"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
	UnitKind    string     `json:"unit_kind"`
	TenantID    string     `json:"tenant_id"`
	Amount      int64      `json:"amount"`
	ActorID     string     `json:"actor_id"`
	Reason      string     `json:"reason"`
	GrantKey    string     `json:"grant_key"`
}

// GrantWallet delivers one photo or video unit lot of an order (POST /internal/v1/unit-wallet/grants). The key is the
// frozen order key (one per kind), so a retry is an idempotent replay.
func (c *UsageCreditClient) GrantWallet(ctx context.Context, request domain.UnitWalletGrantRequest) (bool, error) {
	if !c.Configured() {
		return false, errors.New("usage credit client is not configured")
	}
	body, err := json.Marshal(usageWalletGrantBody{
		UnitKind: request.Kind, TenantID: request.TenantID, Amount: request.Amount, ActorID: request.Actor, Reason: request.Reason,
		AvailableAt: request.AvailableAt, ExpiresAt: request.ExpiresAt, GrantKey: request.Key,
	})
	if err != nil {
		return false, err
	}
	return c.postGrant(ctx, "/internal/v1/unit-wallet/grants", body)
}

// ConsumeWallet charges units of one kind (POST /internal/v1/unit-wallet/consumptions). The key makes a retry a replay.
// Not enough units of that kind is domain.ErrUnitsInsufficient; the same key with other content is domain.ErrIdempotencyConflict.
func (c *UsageCreditClient) ConsumeWallet(ctx context.Context, kind, tenantID string, amount int64, key, actor, reason string) error {
	return c.walletCall(ctx, "/internal/v1/unit-wallet/consumptions", map[string]any{
		"unit_kind": kind, "tenant_id": tenantID, "amount": amount, "actor_id": actor, "reason": reason, "request_key": key})
}

// RefundWallet returns units taken by ConsumeWallet, in the same kind (POST /internal/v1/unit-wallet/refunds), idempotent by refundKey.
func (c *UsageCreditClient) RefundWallet(ctx context.Context, kind, tenantID, consumeKey string, amount int64, refundKey, actor, reason string) error {
	return c.walletCall(ctx, "/internal/v1/unit-wallet/refunds", map[string]any{
		"unit_kind": kind, "tenant_id": tenantID, "consume_key": consumeKey, "amount": amount, "actor_id": actor, "reason": reason, "refund_key": refundKey,
		"fence_if_missing": true}) // the media-order compensation closes a key that was never consumed
}

func (c *UsageCreditClient) walletCall(ctx context.Context, path string, payload map[string]any) error {
	if !c.Configured() {
		return domain.ErrUnitsUnavailable
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Livento-Internal-Secret", c.secret)
	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", domain.ErrUnitsUnavailable, err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
	if resp.StatusCode == http.StatusOK {
		return nil
	}
	var reply struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(data, &reply)
	switch reply.Error.Code {
	case "UNIT_WALLET_INSUFFICIENT":
		return domain.ErrUnitsInsufficient
	case "UNIT_WALLET_KEY_CONFLICT":
		return domain.ErrIdempotencyConflict
	case "UNIT_CONSUMPTION_FENCED":
		return domain.ErrUnitsFenced
	case "UNIT_WALLET_CONSUMPTION_NOT_FOUND":
		return domain.ErrNotFound // a refund of a key that was never charged
	}
	return fmt.Errorf("%w: usage-service answered HTTP %d", domain.ErrUnitsUnavailable, resp.StatusCode)
}

type usageClawbackBody struct {
	UnitKind   string `json:"unit_kind,omitempty"`
	TenantID   string `json:"tenant_id"`
	GrantKey   string `json:"grant_key"`
	RequestKey string `json:"request_key"`
	ActorID    string `json:"actor_id"`
	Reason     string `json:"reason"`
}

var _ domain.OrderClawbacker = (*UsageCreditClient)(nil)

// ClawbackMinutes asks usage-service to take back the unspent minutes of one order's grant (POST /internal/v1/live-credits/clawbacks).
func (c *UsageCreditClient) ClawbackMinutes(ctx context.Context, tenantID, grantKey, requestKey, actor string) (int64, int64, error) {
	var out struct{ GrantedMS, RecoveredMS int64 }
	err := c.postClawback(ctx, "/internal/v1/live-credits/clawbacks", "", tenantID, grantKey, requestKey, actor, &struct {
		Granted   *int64 `json:"granted_ms"`
		Recovered *int64 `json:"recovered_ms"`
	}{&out.GrantedMS, &out.RecoveredMS})
	return out.GrantedMS, out.RecoveredMS, err
}

// ClawbackWallet does the same for one kind of unit lot (POST /internal/v1/unit-wallet/clawbacks).
func (c *UsageCreditClient) ClawbackWallet(ctx context.Context, kind, tenantID, grantKey, requestKey, actor string) (int64, int64, error) {
	var granted, recovered int64
	err := c.postClawback(ctx, "/internal/v1/unit-wallet/clawbacks", kind, tenantID, grantKey, requestKey, actor, &struct {
		Granted   *int64 `json:"granted"`
		Recovered *int64 `json:"recovered"`
	}{&granted, &recovered})
	return granted, recovered, err
}

func (c *UsageCreditClient) postClawback(ctx context.Context, path, kind, tenantID, grantKey, requestKey, actor string, into any) error {
	if !c.Configured() {
		return errors.New("usage credit client is not configured")
	}
	body, err := json.Marshal(usageClawbackBody{UnitKind: kind, TenantID: tenantID, GrantKey: grantKey, RequestKey: requestKey, ActorID: actor, Reason: "order_refund"})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Livento-Internal-Secret", c.secret)
	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("clawback request: %w", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
	if resp.StatusCode == http.StatusConflict {
		var e struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if json.Unmarshal(data, &e) == nil && e.Error.Code == "TENANT_LIVE_SESSION_ACTIVE" {
			return domain.ErrTenantLiveSessionActive
		}
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("usage-service answered HTTP %d", resp.StatusCode)
	}
	var env struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(data, &env); err != nil || len(env.Data) == 0 {
		return errors.New("usage-service clawback answer is not understood")
	}
	return json.Unmarshal(env.Data, into)
}
