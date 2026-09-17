package tiktokshop

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"
)

const (
	WebhookScope                         = "seller.authorization.info"
	EventSellerDeauthorization           = "SELLER_DEAUTHORIZATION"
	EventUpcomingAuthorizationExpiration = "UPCOMING_AUTHORIZATION_EXPIRATION"
	webhooksPath                         = "/event/202309/webhooks"
)

type ShopWebhook struct {
	EventType  string `json:"event_type"`
	Address    string `json:"address"`
	CreateTime int64  `json:"create_time"`
	UpdateTime int64  `json:"update_time"`
}

type ShopWebhooks struct {
	Webhooks   []ShopWebhook `json:"webhooks"`
	TotalCount int           `json:"total_count"`
}

// GetShopWebhooks requires a seller token and the cipher returned by authorized shops.
// Caller must resolve both from the same authenticated tenant connection.
func (c *Client) GetShopWebhooks(ctx context.Context, accessToken, shopCipher string) (*ShopWebhooks, error) {
	data, err := c.do(ctx, http.MethodGet, webhooksPath, accessToken, shopCipher, nil)
	if err != nil {
		return nil, err
	}
	var result struct {
		Webhooks   []ShopWebhook `json:"webhooks"`
		TotalCount *int          `json:"total_count"`
	}
	if json.Unmarshal(data, &result) != nil || result.TotalCount == nil || *result.TotalCount != len(result.Webhooks) {
		return nil, ErrInvalidResponse
	}
	seen := map[string]bool{}
	for _, webhook := range result.Webhooks {
		if !validEventType(webhook.EventType) || strings.TrimSpace(webhook.Address) == "" || seen[webhook.EventType] {
			return nil, ErrInvalidResponse
		}
		seen[webhook.EventType] = true
	}
	if result.Webhooks == nil {
		result.Webhooks = []ShopWebhook{}
	}
	return &ShopWebhooks{Webhooks: result.Webhooks, TotalCount: *result.TotalCount}, nil
}

// UpdateShopWebhook sends one PUT, with no implicit retries. The caller should
// read back the subscription after an ambiguous transport outcome before retrying.
// Livento limits newly configured callbacks to HTTPS addresses without credentials.
func (c *Client) UpdateShopWebhook(ctx context.Context, accessToken, shopCipher, eventType, address string) error {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" || utf8.RuneCountInString(address) > 255 || !validEventType(eventType) {
		return ErrValidation
	}
	body, err := json.Marshal(struct {
		Address   string `json:"address"`
		EventType string `json:"event_type"`
	}{Address: address, EventType: eventType})
	if err != nil {
		return ErrValidation
	}
	_, err = c.do(ctx, http.MethodPut, webhooksPath, accessToken, shopCipher, body)
	return err
}

// DeleteShopWebhook removes only the named topic, retaining other subscriptions.
// TikTok documents success even when that topic is already absent.
func (c *Client) DeleteShopWebhook(ctx context.Context, accessToken, shopCipher, eventType string) error {
	if !validEventType(eventType) {
		return ErrValidation
	}
	body, err := json.Marshal(struct {
		EventType string `json:"event_type"`
	}{EventType: eventType})
	if err != nil {
		return ErrValidation
	}
	_, err = c.do(ctx, http.MethodDelete, webhooksPath, accessToken, shopCipher, body)
	return err
}

func validEventType(value string) bool {
	if len(value) == 0 || len(value) > 128 {
		return false
	}
	for _, char := range value {
		if char != '_' && (char < 'A' || char > 'Z') {
			return false
		}
	}
	return true
}
