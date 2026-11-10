package domain

import (
	"context"
	"errors"
	"time"
)

// Operator commands on payment orders (Group 3B). Money is never moved by this system: a refund is the RECORD of a manual
// transfer the operator made elsewhere, plus the best-effort reversal of what the order granted.

// OrderStateError is a refused transition. Code is a stable machine value the admin API forwards (HTTP 409).
type OrderStateError struct{ Code string }

func (e *OrderStateError) Error() string { return "order state refuses the command: " + e.Code }

const (
	OrderRefundPending = "pending"  // recorded, entitlement clawback not finished (safe to repeat the same command)
	OrderRefunded      = "refunded" // finished; recovered < granted says which units were already spent or expired
)

var (
	// ErrRefundAmount: only FULL refunds are recorded (partial money refunds happen outside the system).
	ErrRefundAmount = errors.New("refund amount must equal the order amount")
	// ErrTenantLiveSessionActive: the tenant has an open session, unsettled usage or an active lease; the refund stays pending.
	ErrTenantLiveSessionActive = errors.New("tenant has an active live session")
	// ErrRefundOverrideReason: acknowledge_used_units needs a reason of at least MinOverrideReasonRunes characters.
	ErrRefundOverrideReason = errors.New("refunding used units needs a reason of at least 10 characters")
)

// Stable 409 codes of a refused refund.
const (
	RefundUnitsAlreadyUsed = "REFUND_UNITS_ALREADY_USED" // part of the order's grant was consumed and no override was sent
	RefundMediaOrderOpen   = "REFUND_MEDIA_ORDER_OPEN"   // an open photo/video order consumed units from this order's grant

	MinOverrideReasonRunes = 10
)

type OrderRefundInput struct {
	OrderID           string
	Operator          string
	Reason            string
	ProviderReference string
	AmountVND         int64
	// AcknowledgeUsedUnits lets a refund proceed although part of the grant was consumed (only the unused part is clawed back).
	AcknowledgeUsedUnits bool
}

// OrderRefund is the stored refund. Recovered values are nil while pending.
type OrderRefund struct {
	OrderID            string     `json:"order_id"`
	TenantID           string     `json:"-"`
	GrantKey           string     `json:"-"`
	State              string     `json:"state"`
	AmountVND          int64      `json:"amount_vnd"`
	Reason             string     `json:"reason"`
	Operator           string     `json:"operator"`
	ProviderReference  *string    `json:"provider_reference"`
	MinutesGrantedMS   int64      `json:"-"`
	MinutesRecoveredMS *int64     `json:"-"`
	PhotoGranted       int64      `json:"-"`
	PhotoRecovered     *int64     `json:"-"`
	VideoGranted       int64      `json:"-"`
	VideoRecovered     *int64     `json:"-"`
	RequestedAt        time.Time  `json:"requested_at"`
	CompletedAt        *time.Time `json:"completed_at"`
}

// OrderAdminStore is implemented by the Postgres repository.
type OrderAdminStore interface {
	// AdminCancelOrder moves an unpaid pending order to cancelled (replayed=true when an operator already did).
	AdminCancelOrder(ctx context.Context, orderID, operator, reason string) (replayed bool, err error)
	// AdminBeginRefund records the refund of a paid order exactly once; an existing refund is returned unchanged.
	AdminBeginRefund(ctx context.Context, in OrderRefundInput) (refund OrderRefund, replayed bool, err error)
	// AdminFinishRefund stores the clawback outcome of a pending refund (a finished refund is returned unchanged).
	AdminFinishRefund(ctx context.Context, orderID string, minutesRecoveredMS, photoRecovered, videoRecovered int64) (OrderRefund, error)
}

// OrderClawbacker takes back the unspent part of one order's grants. Both calls are idempotent on requestKey and never
// return more than was granted. granted==0 with no error means the wallet holds no such grant.
type OrderClawbacker interface {
	ClawbackMinutes(ctx context.Context, tenantID, grantKey, requestKey, actor string) (granted, recovered int64, err error)
	// ClawbackWallet takes back one kind ("photo" or "video") of unit lot.
	ClawbackWallet(ctx context.Context, kind, tenantID, grantKey, requestKey, actor string) (granted, recovered int64, err error)
}
