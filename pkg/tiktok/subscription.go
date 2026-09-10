package tiktok

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
)

// ──────────────────────────────────────────────────────────────────────────────
// Types
// ──────────────────────────────────────────────────────────────────────────────

// SubscriptionInfo describes a user's subscription to a tier.
type SubscriptionInfo struct {
	SubscriptionID            string `json:"subscription_id"`
	TierID                    string `json:"tier_id"`
	IsSubscriptionRightsValid bool   `json:"is_subscription_rights_valid"`
	IsRenewalNormal           bool   `json:"is_renewal_normal"`
	TradeOrderID              string `json:"trade_order_id"`
	// BeginTime and EndTime are Unix timestamps.
	BeginTime      int64  `json:"begin_time"`
	EndTime        int64  `json:"end_time"`
	NextDeductTime int64  `json:"next_duduct_time"` // TikTok typo in API — kept as-is
	PayType        string `json:"pay_type"`         // "IAP" | "WEB" | "ACA"
	IsSandbox      bool   `json:"is_sandbox"`
}

// SubscriptionTierInfo contains pricing and display data for a subscription plan.
type SubscriptionTierInfo struct {
	TierID         string `json:"tier_id"`
	Title          string `json:"title"`
	Description    string `json:"description"`
	Price          string `json:"price"`          // localised price string e.g. "$4.99"
	PriceCurrency  string `json:"price_currency"` // ISO-4217
	PeriodType     string `json:"period_type"`    // "MONTHLY" | "ANNUAL"
	DevicePlatform string `json:"device_platform"`
}

// ──────────────────────────────────────────────────────────────────────────────
// Response envelopes (internal use)
// ──────────────────────────────────────────────────────────────────────────────

type createSubscriptionResponse struct {
	Data struct {
		TradeOrderID string `json:"trade_order_id"`
	} `json:"data"`
	Error ErrorObject `json:"error"`
}

type getActiveSubscriptionsResponse struct {
	Data struct {
		Subscriptions []SubscriptionInfo `json:"subscriptions"`
	} `json:"data"`
	Error ErrorObject `json:"error"`
}

type getSubscriptionTierInfoResponse struct {
	Data struct {
		TierInfos []SubscriptionTierInfo `json:"tier_infos"`
	} `json:"data"`
	Error ErrorObject `json:"error"`
}

// ──────────────────────────────────────────────────────────────────────────────
// Client methods
// ──────────────────────────────────────────────────────────────────────────────

// CreateSubscription creates a new recurring subscription for the authenticated user.
//
// Endpoint: POST https://open.tiktokapis.com/v2/minis/subscription/create/
//
// tierID comes from the SKU approved on the TikTok Developer Portal.
// Sandbox tier IDs: sandbox_499_1M, sandbox_1347_3M, sandbox_699_1M, sandbox_1887_3M.
//
// Returns the TikTok trade_order_id that the client passes to TTMinis.game.pay().
func (c *Client) CreateSubscription(ctx context.Context, accessToken, tierID, orderID, productName string) (string, error) {
	const path = "/v2/minis/subscription/create/"

	payload := map[string]any{
		"tier_id": tierID,
		"order_info": map[string]string{
			"order_id":     orderID,
			"product_name": productName,
		},
	}

	bodyBytes, _ := json.Marshal(payload)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+path, bytes.NewBuffer(bodyBytes))
	if err != nil {
		return "", fmt.Errorf("build create subscription request: %w", err)
	}
	httpReq.Header.Set("Authorization", "Bearer "+accessToken)
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := c.HTTPClient.Do(httpReq)
	if err != nil {
		return "", fmt.Errorf("send create subscription request: %w", err)
	}
	defer resp.Body.Close()

	var result createSubscriptionResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return "", fmt.Errorf("decode create subscription response: %w", err)
	}
	if err := result.Error.AsError(); err != nil {
		return "", fmt.Errorf("create subscription: %w", err)
	}

	return result.Data.TradeOrderID, nil
}

// GetActiveSubscriptions returns all currently-active subscriptions for the user.
//
// Endpoint: POST https://open.tiktokapis.com/v2/minis/subscription/get_active_list/
func (c *Client) GetActiveSubscriptions(ctx context.Context, accessToken string) ([]SubscriptionInfo, error) {
	const path = "/v2/minis/subscription/get_active_list/"

	// TikTok expects an application/json body even if it's empty.
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+path, bytes.NewBuffer([]byte("{}")))
	if err != nil {
		return nil, fmt.Errorf("build get active subscriptions request: %w", err)
	}
	httpReq.Header.Set("Authorization", "Bearer "+accessToken)
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := c.HTTPClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("send get active subscriptions request: %w", err)
	}
	defer resp.Body.Close()

	var result getActiveSubscriptionsResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("decode get active subscriptions response: %w", err)
	}
	if err := result.Error.AsError(); err != nil {
		return nil, fmt.Errorf("get active subscriptions: %w", err)
	}

	return result.Data.Subscriptions, nil
}

// GetSubscriptionTierInfo retrieves localised pricing and display information
// for a list of tier IDs.
//
// Endpoint: POST https://open.tiktokapis.com/v2/minis/subscription/get_subscription_tier_info/
//
// devicePlatform should be "android" or "iphone"; defaults to "iphone" if empty.
func (c *Client) GetSubscriptionTierInfo(ctx context.Context, accessToken string, tierIDs []string, devicePlatform string) ([]SubscriptionTierInfo, error) {
	const path = "/v2/minis/subscription/get_subscription_tier_info/"

	if devicePlatform == "" {
		devicePlatform = "iphone"
	}

	payload := map[string]any{
		"tier_ids":        tierIDs,
		"device_platform": devicePlatform,
	}
	bodyBytes, _ := json.Marshal(payload)

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+path, bytes.NewBuffer(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("build get subscription tier info request: %w", err)
	}
	httpReq.Header.Set("Authorization", "Bearer "+accessToken)
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := c.HTTPClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("send get subscription tier info request: %w", err)
	}
	defer resp.Body.Close()

	var result getSubscriptionTierInfoResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("decode get subscription tier info response: %w", err)
	}
	if err := result.Error.AsError(); err != nil {
		return nil, fmt.Errorf("get subscription tier info: %w", err)
	}

	return result.Data.TierInfos, nil
}
