package usecase

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

// OrderAdmin runs the operator commands on payment orders: cancel an unpaid order, record a manual refund of a paid one and take
// back what that order granted, as far as it is still unspent. Nothing here calls a payment provider.
type OrderAdmin struct {
	store     domain.OrderAdminStore
	clawbacks domain.OrderClawbacker
}

func NewOrderAdmin(store domain.OrderAdminStore, clawbacks domain.OrderClawbacker) *OrderAdmin {
	return &OrderAdmin{store: store, clawbacks: clawbacks}
}

type OrderCancelResult struct {
	OrderID  string `json:"order_id"`
	Status   string `json:"status"`
	Replayed bool   `json:"replayed"`
}

// Part reports one entitlement: Unrecovered = Granted - Recovered is spent, expired or unknown and stays with the customer.
type OrderRefundPart struct {
	Granted     int64  `json:"granted"`
	Recovered   *int64 `json:"recovered"`
	Unrecovered *int64 `json:"unrecovered"`
}

type OrderRefundResult struct {
	domain.OrderRefund
	// Partial is true when the refund finished but some granted units could not be taken back.
	Partial  bool            `json:"partial_clawback"`
	Minutes  OrderRefundPart `json:"minutes_ms"`
	Photo    OrderRefundPart `json:"photo_units"`
	Video    OrderRefundPart `json:"video_units"`
	Replayed bool            `json:"replayed"`
}

func validText(s string, max int) bool {
	return s != "" && utf8.ValidString(s) && utf8.RuneCountInString(s) <= max && !strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

func validOperator(s string) bool { return validText(s, 100) }

func (a *OrderAdmin) Cancel(ctx context.Context, orderID, operator, reason string) (OrderCancelResult, error) {
	orderID, operator, reason = clean(orderID), clean(operator), clean(reason)
	if !validUUIDs(orderID) || !validOperator(operator) || !validText(reason, 200) {
		return OrderCancelResult{}, domain.ErrInvalidInput
	}
	replayed, err := a.store.AdminCancelOrder(ctx, orderID, operator, reason)
	if err != nil {
		return OrderCancelResult{}, err
	}
	return OrderCancelResult{OrderID: orderID, Status: "cancelled", Replayed: replayed}, nil
}

// Refund is idempotent per order. The refund row is committed BEFORE any clawback, so a crash or an unreachable wallet leaves a
// `pending` refund; repeating the same command resumes it (the clawbacks are idempotent on the order's key).
func (a *OrderAdmin) Refund(ctx context.Context, in domain.OrderRefundInput) (OrderRefundResult, error) {
	in.OrderID, in.Operator, in.Reason, in.ProviderReference = clean(in.OrderID), clean(in.Operator), clean(in.Reason), clean(in.ProviderReference)
	if !validUUIDs(in.OrderID) || !validOperator(in.Operator) || !validText(in.Reason, 200) || in.AmountVND < 1 ||
		(in.ProviderReference != "" && !validText(in.ProviderReference, 120)) {
		return OrderRefundResult{}, domain.ErrInvalidInput
	}
	if in.AcknowledgeUsedUnits && utf8.RuneCountInString(in.Reason) < domain.MinOverrideReasonRunes {
		return OrderRefundResult{}, domain.ErrRefundOverrideReason
	}
	refund, replayed, err := a.store.AdminBeginRefund(ctx, in)
	if err != nil {
		return OrderRefundResult{}, err
	}
	if refund.State == domain.OrderRefundPending {
		var minutes, photo, video int64
		actor := "operator:" + refund.Operator
		key := "refund:" + refund.OrderID
		if refund.MinutesGrantedMS > 0 {
			if a.clawbacks == nil {
				return a.result(refund, replayed), errClawbackUnavailable
			}
			_, minutes, err = a.clawbacks.ClawbackMinutes(ctx, refund.TenantID, refund.GrantKey, key, actor)
			if errors.Is(err, domain.ErrTenantLiveSessionActive) {
				return a.result(refund, replayed), err
			}
			if err != nil {
				return a.result(refund, replayed), errors.Join(errClawbackUnavailable, err)
			}
		}
		for _, lot := range []struct {
			kind      string
			granted   int64
			recovered *int64
		}{{"photo", refund.PhotoGranted, &photo}, {"video", refund.VideoGranted, &video}} {
			if lot.granted == 0 {
				continue
			}
			if a.clawbacks == nil {
				return a.result(refund, replayed), errClawbackUnavailable
			}
			// one request key per kind: the wallet keeps one receipt per (tenant, kind, key)
			_, *lot.recovered, err = a.clawbacks.ClawbackWallet(ctx, lot.kind, refund.TenantID, refund.GrantKey, key, actor)
			if err != nil {
				return a.result(refund, replayed), errors.Join(errClawbackUnavailable, err)
			}
		}
		if refund, err = a.store.AdminFinishRefund(ctx, refund.OrderID, minutes, photo, video); err != nil {
			return a.result(refund, replayed), err
		}
	}
	return a.result(refund, replayed), nil
}

// ErrClawbackUnavailable: the refund is recorded (pending) but the wallet could not be reached; repeat the same command.
var errClawbackUnavailable = errors.New("entitlement clawback unavailable")

func IsClawbackUnavailable(err error) bool { return errors.Is(err, errClawbackUnavailable) }

func (a *OrderAdmin) result(f domain.OrderRefund, replayed bool) OrderRefundResult {
	out := OrderRefundResult{OrderRefund: f, Replayed: replayed}
	out.Minutes = part(f.MinutesGrantedMS, f.MinutesRecoveredMS)
	out.Photo = part(f.PhotoGranted, f.PhotoRecovered)
	out.Video = part(f.VideoGranted, f.VideoRecovered)
	out.Partial = f.State == domain.OrderRefunded && f.MinutesRecoveredMS != nil && f.PhotoRecovered != nil && f.VideoRecovered != nil &&
		(*f.MinutesRecoveredMS < f.MinutesGrantedMS || *f.PhotoRecovered < f.PhotoGranted || *f.VideoRecovered < f.VideoGranted)
	return out
}

func part(granted int64, recovered *int64) OrderRefundPart {
	p := OrderRefundPart{Granted: granted, Recovered: recovered}
	if recovered != nil {
		u := granted - *recovered
		p.Unrecovered = &u
	}
	return p
}
