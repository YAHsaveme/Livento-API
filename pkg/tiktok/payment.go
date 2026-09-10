package tiktok

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
)

// ──────────────────────────────────────────────────────────────────────────────
// Request / Response types
// ──────────────────────────────────────────────────────────────────────────────

// TokenType is the currency used inside TikTok Mini Games.
const TokenTypeBeans = "BEANS"

// OrderInfoObject describes the product being purchased.
type OrderInfoObject struct {
	// OrderID is YOUR internal order ID (must be unique per app + user).
	OrderID string `json:"order_id"`
	// ProductName is the display name shown to the user.
	ProductName string `json:"product_name"`
	// ProductID is the SKU / catalog ID in your system.
	ProductID string `json:"product_id"`
	// OrderURL is a deep-link that lets users view order details.
	OrderURL string `json:"order_url"`
	// Quantity purchased (usually 1 for digital goods).
	Quantity int `json:"quantity"`
	// QuantityUnit e.g. "gift", "session", "badge".
	QuantityUnit string `json:"quantity_unit"`
	// ImageURL is the product thumbnail shown during checkout.
	ImageURL string `json:"image_url"`
}

// CreateOrderRequest is the body sent to TikTok to create a trade order.
type CreateOrderRequest struct {
	// TokenType must be "BEANS".
	TokenType string `json:"token_type"`
	// TokenAmount is the price in Beans — ALWAYS set this from backend, never trust frontend.
	TokenAmount int             `json:"token_amount"`
	OrderInfo   OrderInfoObject `json:"order_info"`
}

// CreateOrderResponse wraps the TikTok create-order response.
type CreateOrderResponse struct {
	Data struct {
		TradeOrderID string `json:"trade_order_id"`
	} `json:"data"`
	Error ErrorObject `json:"error"`
}

// QueryOrderResponse wraps the TikTok query-order response.
type QueryOrderResponse struct {
	Data struct {
		TradeOrderID     string `json:"trade_order_id"`
		TradeOrderStatus string `json:"trade_order_status"` // "PENDING" | "SUCCESS"
	} `json:"data"`
	Error ErrorObject `json:"error"`
}

// TierInfo describes a single Beans tier (price point).
type TierInfo struct {
	TierID      string `json:"tier_id"`
	TokenType   string `json:"token_type"`
	TokenAmount int    `json:"token_amount"`
	Title       string `json:"title"`
	Description string `json:"description"`
	ImageURL    string `json:"image_url"`
}

// GetTierInfosResponse wraps the response for the get-tier-infos endpoint.
type GetTierInfosResponse struct {
	Data struct {
		TierInfos []TierInfo `json:"tier_infos"`
	} `json:"data"`
	Error ErrorObject `json:"error"`
}

// CheckRedeemAmountsResponse wraps the validity check response.
type CheckRedeemAmountsResponse struct {
	Data struct {
		Valid bool `json:"valid"`
	} `json:"data"`
	Error ErrorObject `json:"error"`
}

// ──────────────────────────────────────────────────────────────────────────────
// Client methods
// ──────────────────────────────────────────────────────────────────────────────

// CreateOrder creates a TikTok trade order that the client can then confirm
// via TTMinis.game.pay().
//
// Endpoint: POST https://open.tiktokapis.com/v2/minis/trade_order/create/
//
// IMPORTANT: TokenAmount MUST come from your backend product catalogue — never
// accept it from the client to prevent price tampering.
func (c *Client) CreateOrder(ctx context.Context, accessToken string, req *CreateOrderRequest) (string, error) {
	const path = "/v2/minis/trade_order/create/"

	bodyBytes, err := json.Marshal(req)
	if err != nil {
		return "", fmt.Errorf("marshal create order request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+path, bytes.NewBuffer(bodyBytes))
	if err != nil {
		return "", fmt.Errorf("build create order request: %w", err)
	}
	httpReq.Header.Set("Authorization", "Bearer "+accessToken)
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := c.HTTPClient.Do(httpReq)
	if err != nil {
		return "", fmt.Errorf("send create order request: %w", err)
	}
	defer resp.Body.Close()

	var result CreateOrderResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return "", fmt.Errorf("decode create order response: %w", err)
	}
	if err := result.Error.AsError(); err != nil {
		return "", fmt.Errorf("create order: %w", err)
	}

	return result.Data.TradeOrderID, nil
}

// QueryOrder returns the current status of a trade order ("PENDING" or "SUCCESS").
//
// Endpoint: POST https://open.tiktokapis.com/v2/minis/trade_order/query/
//
// Tip: Use this for server-side polling as a fallback; rely on webhooks as the
// primary delivery mechanism.
func (c *Client) QueryOrder(ctx context.Context, accessToken, tradeOrderID string) (string, error) {
	const path = "/v2/minis/trade_order/query/"

	bodyBytes, _ := json.Marshal(map[string]string{"trade_order_id": tradeOrderID})

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+path, bytes.NewBuffer(bodyBytes))
	if err != nil {
		return "", fmt.Errorf("build query order request: %w", err)
	}
	httpReq.Header.Set("Authorization", "Bearer "+accessToken)
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := c.HTTPClient.Do(httpReq)
	if err != nil {
		return "", fmt.Errorf("send query order request: %w", err)
	}
	defer resp.Body.Close()

	var result QueryOrderResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return "", fmt.Errorf("decode query order response: %w", err)
	}
	if err := result.Error.AsError(); err != nil {
		return "", fmt.Errorf("query order: %w", err)
	}

	return result.Data.TradeOrderStatus, nil
}

// CheckRedeemAmounts validates whether the given Beans amounts comply with
// TikTok's monetisation policy.
//
// Endpoint: POST https://open.tiktokapis.com/v2/minis/utility/check_redeem_amounts/
//
// Call this once at startup or when loading your product catalogue to ensure
// that your prices are policy-compliant.
func (c *Client) CheckRedeemAmounts(ctx context.Context, accessToken string, amounts []int) (bool, error) {
	const path = "/v2/minis/utility/check_redeem_amounts/"

	bodyBytes, _ := json.Marshal(map[string]any{
		"token_type":    TokenTypeBeans,
		"token_amounts": amounts,
	})

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+path, bytes.NewBuffer(bodyBytes))
	if err != nil {
		return false, fmt.Errorf("build check redeem amounts request: %w", err)
	}
	httpReq.Header.Set("Authorization", "Bearer "+accessToken)
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := c.HTTPClient.Do(httpReq)
	if err != nil {
		return false, fmt.Errorf("send check redeem amounts request: %w", err)
	}
	defer resp.Body.Close()

	var result CheckRedeemAmountsResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return false, fmt.Errorf("decode check redeem amounts response: %w", err)
	}
	if err := result.Error.AsError(); err != nil {
		return false, fmt.Errorf("check redeem amounts: %w", err)
	}

	return result.Data.Valid, nil
}

// GetTierInfos retrieves pricing and display information for a list of tier IDs.
//
// Endpoint: POST https://open.tiktokapis.com/v2/minis/trade_order/get_tier_infos/
func (c *Client) GetTierInfos(ctx context.Context, accessToken string, tierIDs []string) ([]TierInfo, error) {
	const path = "/v2/minis/trade_order/get_tier_infos/"

	bodyBytes, _ := json.Marshal(map[string]any{"tier_ids": tierIDs})

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+path, bytes.NewBuffer(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("build get tier infos request: %w", err)
	}
	httpReq.Header.Set("Authorization", "Bearer "+accessToken)
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := c.HTTPClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("send get tier infos request: %w", err)
	}
	defer resp.Body.Close()

	var result GetTierInfosResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("decode get tier infos response: %w", err)
	}
	if err := result.Error.AsError(); err != nil {
		return nil, fmt.Errorf("get tier infos: %w", err)
	}

	return result.Data.TierInfos, nil
}
