package domain

import "time"

// TemplateWalletExpiring is the reminder sent before photo/video units or live minutes lapse.
const TemplateWalletExpiring = "wallet_expiring"

// ExpiringLot is one balance that lapses soon. Kind is "live", "photo" or "video"; Remaining is in the unit the customer
// sees (whole minutes for live, lượt for photo/video).
type ExpiringLot struct {
	Kind      string
	Remaining int64
	ExpiresAt time.Time
}
