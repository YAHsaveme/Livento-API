package usecase

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

// deliverCreditBestEffort tries the grant of a just-settled order. It never fails the payment
// callback: a failure leaves the order pending and the background worker retries the SAME grant.
func (u *CustomerUsecase) deliverCreditBestEffort(ctx context.Context, order *domain.PaymentOrder) {
	if order == nil || order.CreditGrantStatus != domain.CreditGrantPending {
		return
	}
	claimed, err := u.repository.ClaimCreditGrant(ctx, order.ID, u.config.GrantClaimTimeout)
	if err != nil {
		return // held by the worker or already granted
	}
	u.deliverCredit(ctx, *claimed)
}

// deliverCredit sends the frozen grant payloads to the live-minute ledger and to the photo and video unit lots. The grant key is fixed
// per order, so a retry after a timeout that actually committed on the other side is a replay.
func (u *CustomerUsecase) deliverCredit(ctx context.Context, order domain.PaymentOrder) {
	if u.credits == nil {
		slog.Warn("credit grant skipped: no Live Credit client configured", "order_id", order.ID)
		return
	}
	var availableAt, expiresAt *time.Time
	if order.CreditValiditySeconds != nil && order.PaidAt != nil {
		t := order.PaidAt.Add(time.Duration(*order.CreditValiditySeconds) * time.Second)
		expiresAt = &t
		availableAt = order.PaidAt
	}
	if (order.PhotoUnits > 0 || order.VideoUnits > 0) && u.wallet == nil {
		slog.Warn("unit grant skipped: no unit wallet client configured", "order_id", order.ID)
		return
	}
	// Every grant (minutes, photo lot, video lot) is idempotent on the same frozen key (and kind), so a retry after only some
	// of them committed replays those and delivers the rest; the order is marked granted only after all succeeded.
	var err error
	if order.CreditGrantMS > 0 || (order.PhotoUnits == 0 && order.VideoUnits == 0) { // a units-only pack has no minute lot
		_, err = u.credits.Grant(ctx, domain.CreditGrantRequest{
			TenantID: order.TenantID, AmountMS: order.CreditGrantMS, Actor: "system:payment",
			Reason: order.GrantReason, Key: order.GrantKey, OrderID: order.ID, AvailableAt: availableAt, ExpiresAt: expiresAt,
		})
	}
	for _, lot := range []struct {
		kind   string
		amount int
	}{{"photo", order.PhotoUnits}, {"video", order.VideoUnits}} {
		if err != nil || lot.amount == 0 {
			continue
		}
		_, err = u.wallet.GrantWallet(ctx, domain.UnitWalletGrantRequest{
			Kind: lot.kind, TenantID: order.TenantID, Amount: int64(lot.amount), Actor: "system:payment",
			Reason: order.GrantReason, Key: order.GrantKey, OrderID: order.ID, AvailableAt: availableAt, ExpiresAt: expiresAt,
		})
	}
	if err == nil {
		if markErr := u.repository.MarkCreditGranted(ctx, order.ID); markErr != nil {
			// The grant exists; the next retry replays the grant and records it.
			slog.Error("credit granted but not recorded; will replay", "order_id", order.ID, "error_kind", "mark_granted")
		}
		return
	}
	attempts := order.CreditGrantAttempts + 1
	failed := attempts >= u.config.GrantMaxAttempts
	if markErr := u.repository.MarkCreditGrantAttempt(ctx, order.ID, failed, time.Now().Add(u.grantBackoff(attempts))); markErr != nil {
		slog.Error("credit grant attempt not recorded", "order_id", order.ID, "error_kind", "mark_attempt")
	}
	level := slog.LevelWarn
	if failed {
		level = slog.LevelError
	}
	slog.Log(ctx, level, "credit grant failed", "order_id", order.ID, "attempts", attempts, "parked", failed, "error_kind", "grant")
}

func (u *CustomerUsecase) grantBackoff(attempts int) time.Duration {
	delay := u.config.GrantRetryBase
	for i := 1; i < attempts && delay < u.config.GrantRetryMax; i++ {
		delay *= 2
	}
	if delay > u.config.GrantRetryMax {
		delay = u.config.GrantRetryMax
	}
	return delay
}

// RetryCreditGrant lets an operator resume a parked grant. It is the SAME grant: the frozen key and
// payload are reused, so retrying can never produce a second credit.
func (u *CustomerUsecase) RetryCreditGrant(ctx context.Context, orderID, operator string) error {
	operator = clean(operator)
	if !validUUIDs(clean(orderID)) || operator == "" || len(operator) > 100 {
		return domain.ErrInvalidInput
	}
	if err := u.repository.ResetCreditGrantForRetry(ctx, clean(orderID), operator); err != nil {
		return err
	}
	claimed, err := u.repository.ClaimCreditGrant(ctx, clean(orderID), u.config.GrantClaimTimeout)
	if errors.Is(err, domain.ErrNotFound) {
		return nil // the worker already took it
	}
	if err != nil {
		return err
	}
	u.deliverCredit(ctx, *claimed)
	return nil
}

// RunWorkers drives the credit-grant retries, the expiry of unpaid orders and the reconciliation of
// lost webhooks until ctx ends. Every step is idempotent, so a restart or a second instance is safe.
func (u *CustomerUsecase) RunWorkers(ctx context.Context) {
	ticker := time.NewTicker(u.config.WorkerInterval)
	defer ticker.Stop()
	tick := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		tick++
		u.workOnce(ctx, tick%4 == 0)
	}
}

func (u *CustomerUsecase) workOnce(ctx context.Context, reconcile bool) {
	if u.credits != nil {
		due, err := u.repository.ClaimDueCreditGrants(ctx, 20, u.config.GrantClaimTimeout)
		if err != nil {
			slog.Warn("credit grant claim failed", "error_kind", "claim_grants")
		}
		for _, order := range due {
			u.deliverCredit(ctx, order)
		}
	}
	if _, err := u.repository.ExpirePendingOrders(ctx, time.Now().UTC()); err != nil {
		slog.Warn("order expiry failed", "error_kind", "expire_orders")
	}
	if reconcile {
		u.reconcileOnce(ctx)
	}
}

// reconcileOnce asks each lookup-capable provider about unsettled orders. A confirmed payment
// settles through the same guarded path as a webhook (so it can never double-apply).
func (u *CustomerUsecase) reconcileOnce(ctx context.Context) {
	for name, provider := range u.providers {
		lookup, ok := provider.(domain.PaymentLookup)
		if !ok || provider == nil {
			continue
		}
		orders, err := u.repository.ClaimOrdersToReconcile(ctx, name, u.config.ReconcileWindow, u.config.ReconcileMinGap, 20)
		if err != nil {
			slog.Warn("reconcile claim failed", "provider", name, "error_kind", "claim_reconcile")
			continue
		}
		for _, order := range orders {
			result, err := lookup.LookupPayment(ctx, order.ProviderOrderID)
			if err != nil || result == nil || !result.Paid || result.AmountVND != order.AmountVND ||
				(order.ProviderPaymentLinkID != "" && result.PaymentLinkID != order.ProviderPaymentLinkID) {
				continue // not paid, another amount, or another payment link than the one saved at checkout
			}
			evidence := result.Evidence
			if evidence.Provenance == "" {
				evidence.Provenance = domain.ProvenancePayOSReconcile
			}
			evidence.BeneficiaryMatch = domain.MatchBeneficiary(evidence.BeneficiaryAccount, u.config.ApprovedBeneficiaries)
			applied, err := u.repository.ApplyPaymentCallback(ctx, domain.PaymentCallback{
				Provider: name, EventKey: "reconcile:" + order.ID, ProviderOrderID: order.ProviderOrderID,
				ProviderTransactionID: result.Reference, PaymentLinkID: result.PaymentLinkID,
				AmountVND: order.AmountVND, ResultCode: 0, Payload: []byte(`{"source":"reconcile"}`),
				Evidence: evidence,
			})
			if err != nil {
				slog.Warn("reconcile settle failed", "order_id", order.ID, "error_kind", "reconcile_apply")
				continue
			}
			if applied.Settled {
				slog.Info("order settled by reconciliation", "order_id", order.ID, "provider", name)
				u.deliverCreditBestEffort(ctx, applied.Order)
			}
		}
	}
}
