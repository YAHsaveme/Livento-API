package tiktok

import "fmt"

// ErrorObject is the common error envelope returned by TikTok Open APIs.
type ErrorObject struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	LogID   string `json:"log_id"`
}

// IsOK returns true when the API call succeeded (code is empty or "ok").
func (e ErrorObject) IsOK() bool {
	return e.Code == "" || e.Code == "ok"
}

// AsError converts the ErrorObject into a Go error. Returns nil when IsOK().
func (e ErrorObject) AsError() error {
	if e.IsOK() {
		return nil
	}
	// Check if we have a human-readable message for this code.
	if msg, exists := BusinessErrorMessages[e.Code]; exists {
		return fmt.Errorf("[TikTok %s] %s (log_id: %s)", e.Code, msg, e.LogID)
	}
	return fmt.Errorf("[TikTok %s] %s (log_id: %s)", e.Code, e.Message, e.LogID)
}

// BusinessErrorMessages maps TikTok business error codes to human-readable text.
var BusinessErrorMessages = map[string]string{
	// System errors
	"50001000": "TikTok internal error — retry later",

	// Invalid parameter errors
	"40001000": "Invalid parameter — check request payload",
	"40001001": "Missing required field",
	"40001002": "Parameter value out of range",

	// Authentication errors
	"40100000": "Access token missing or invalid",
	"40100001": "Access token expired — refresh required",
	"40300000": "Insufficient scope / permission denied",

	// Order errors
	"20011002": "Order not found — verify client_key, trade_order_id and user_id",
	"20021001": "Invalid submerchant ID — contact TikTok to enable payments",
	"20021002": "Duplicate order ID — order_id already exists",
	"20001003": "Invalid tier ID",

	// Subscription errors
	"20021101": "Subscription already active — cannot create a new one",
	"20021102": "Subscription canceled — reactivate instead of creating new",
	"20021103": "Subscription paused — resolve current subscription first",
	"20021108": "Subscription change in progress — wait one hour between changes",
	"20021111": "Too close to renewal date — cannot change within 24 hours of renewal",

	// Rate limit
	"42900000": "Rate limit exceeded — slow down requests",
}

// BusinessError converts a TikTok error code into an error value.
func BusinessError(code string) error {
	if msg, ok := BusinessErrorMessages[code]; ok {
		return fmt.Errorf("[TikTok %s] %s", code, msg)
	}
	return fmt.Errorf("[TikTok %s] unknown error", code)
}
