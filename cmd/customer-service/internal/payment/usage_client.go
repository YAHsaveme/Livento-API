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
	TenantID    string     `json:"tenant_id"`
	Amount      int64      `json:"amount"`
	ActorID     string     `json:"actor_id"`
	Reason      string     `json:"reason"`
	GrantKey    string     `json:"grant_key"`
}

// GrantWallet delivers the photo/video credit of an order (POST /internal/v1/credit-wallet/grants). The key is the
// frozen order key, so a retry is an idempotent replay.
func (c *UsageCreditClient) GrantWallet(ctx context.Context, request domain.CreditWalletGrantRequest) (bool, error) {
	if !c.Configured() {
		return false, errors.New("usage credit client is not configured")
	}
	body, err := json.Marshal(usageWalletGrantBody{
		TenantID: request.TenantID, Amount: request.Amount, ActorID: request.Actor, Reason: request.Reason,
		AvailableAt: request.AvailableAt, ExpiresAt: request.ExpiresAt, GrantKey: request.Key,
	})
	if err != nil {
		return false, err
	}
	return c.postGrant(ctx, "/internal/v1/credit-wallet/grants", body)
}
