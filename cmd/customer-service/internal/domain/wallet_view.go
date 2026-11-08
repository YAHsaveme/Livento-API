package domain

import (
	"context"
	"time"
)

// WalletLotView is one non-empty lot as the customer sees it: how much is left and when it lapses (nil = never).
type WalletLotView struct {
	Remaining int64      `json:"remaining"`
	ExpiresAt *time.Time `json:"expires_at"`
}

// WalletKindView is one balance (live minutes, photo units or video units).
type WalletKindView struct {
	Remaining        int64           `json:"remaining"`
	NearestExpiresAt *time.Time      `json:"nearest_expires_at"`
	Lots             []WalletLotView `json:"lots"`
}

// WalletView is the read-only balance of one workspace. Live time is whole minutes, rounded up (a positive sub-minute remainder shows as 1).
type WalletView struct {
	LiveMinutes WalletKindView
	PhotoUnits  WalletKindView
	VideoUnits  WalletKindView
}

// WalletReader reads the balances; any failure is ErrUnitsUnavailable (never zeros).
type WalletReader interface {
	WalletView(ctx context.Context, tenantID string) (WalletView, error)
}
