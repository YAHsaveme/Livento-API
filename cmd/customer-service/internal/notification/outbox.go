package notification

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/cmd/customer-service/internal/repository"
)

// OutboxNotifier implements the repository's SettlementNotifier port for M5: it records the intent to
// email inside the caller's transaction, so a settlement or a credit grant can never exist without
// its notification, and a notification can never exist without its settlement.
//
// It deliberately reports failures instead of swallowing them. The port's contract (asserted by the
// M3 settlement suite) is that a settlement whose notification cannot be written rolls back and the
// provider is allowed to retry. The only failure it absorbs is a duplicate dedupe key, which means
// the same event is being replayed and the email is already queued.
type OutboxNotifier struct {
	outbox        repository.EmailOutbox
	includeAdmins bool
}

// NewOutboxNotifier wires the port. The caller owns the transaction; this type never begins one.
func NewOutboxNotifier(outbox repository.EmailOutbox, includeAdmins bool) *OutboxNotifier {
	return &OutboxNotifier{outbox: outbox, includeAdmins: includeAdmins}
}

// PaymentSettled queues the payment_received message for every recipient of the paying tenant.
func (n *OutboxNotifier) PaymentSettled(ctx context.Context, tx pgx.Tx, order domain.PaymentOrder) error {
	amount := order.AmountVND
	payload := map[string]any{
		"plan_name":    planLabel(order),
		"product_kind": order.ProductKind,
		"amount_vnd":   amount,
		"order_code":   order.ProviderOrderID,
	}
	if order.PaidAt != nil {
		payload["paid_at"] = order.PaidAt.UTC().Format("2006-01-02T15:04:05Z07:00")
	}
	_, err := n.enqueueForTenant(ctx, tx, order.TenantID, domain.TemplatePaymentReceived, payload, "payment_received", order.ID)
	return err
}

// CreditGranted queues the credit_granted message with the frozen grant amount.
func (n *OutboxNotifier) CreditGranted(ctx context.Context, tx pgx.Tx, order domain.PaymentOrder) error {
	if order.CreditGrantMS == 0 {
		return nil // units-only pack: payment_received already covers it; this template speaks of live minutes
	}
	payload := map[string]any{
		"credit_grant_ms": order.CreditGrantMS,
		"credit_minutes":  order.CreditGrantMS / 60000,
		"plan_name":       planLabel(order),
		"product_kind":    order.ProductKind,
	}
	if order.CreditGrantedAt != nil {
		payload["granted_at"] = order.CreditGrantedAt.UTC().Format("2006-01-02T15:04:05Z07:00")
	}
	_, err := n.enqueueForTenant(ctx, tx, order.TenantID, domain.TemplateCreditGranted, payload, "credit_granted", order.ID)
	return err
}

// planLabel is the name the customer knows the product by; the code is only a fallback.
func planLabel(order domain.PaymentOrder) string {
	if strings.TrimSpace(order.PlanName) != "" {
		return order.PlanName
	}
	return order.PlanCode
}

// enqueueForTenant resolves the recipients of the tenant and queues one message each.
//
// The dedupe key is event + template + recipient, so the same event replayed queues nothing new and
// two recipients of one event produce two independent messages. A key is derived from ids only, never
// from the payload, so a replay can never queue the same key with different content. It returns how many recipients now have
// a message queued (a dedupe conflict counts: it is already queued); 0 means nobody was or will be told.
func (n *OutboxNotifier) enqueueForTenant(
	ctx context.Context, tx pgx.Tx, tenantID, template string, payload map[string]any, event, orderID string,
) (int, error) {
	recipients, err := n.outbox.LookupRecipients(ctx, tx, tenantID, n.includeAdmins)
	if err != nil {
		return 0, err
	}
	handled := 0
	for _, recipient := range recipients {
		if event == "session_ended" {
			tag, err := tx.Exec(ctx, `INSERT INTO session_email_receipts(tenant_id,session_id,recipient_user_id) VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, tenantID, orderID, recipient.UserID)
			if err != nil {
				return 0, err
			}
			if tag.RowsAffected() == 0 {
				continue
			}
		}
		err := n.outbox.Enqueue(ctx, tx, domain.NewSystemEmail{
			TenantID:        tenantID,
			RecipientUserID: recipient.UserID,
			ToEmail:         recipient.Email,
			Template:        template,
			Payload:         payload,
			DedupeKey:       fmt.Sprintf("%s:%s:%s", event, orderID, recipient.UserID),
		})
		if err != nil {
			return 0, err
		}
		handled++
	}
	return handled, nil
}

// WalletExpiring queues the expiry reminder for the tenant's recipients. The dedupe key is tenant + day + recipient, so a
// workspace gets at most one reminder email per day (the store also records each lot once).
func (n *OutboxNotifier) WalletExpiring(ctx context.Context, tx pgx.Tx, tenantID, day string, payload map[string]any) (int, error) {
	return n.enqueueForTenant(ctx, tx, tenantID, domain.TemplateWalletExpiring, payload, domain.TemplateWalletExpiring, tenantID+":"+day)
}

// MediaOrderEvent queues one manual photo/video order email for the tenant's recipients (repository.MediaOrderNotifier).
func (n *OutboxNotifier) MediaOrderEvent(ctx context.Context, tx pgx.Tx, tenantID, template string, payload map[string]any, dedupe string) error {
	_, err := n.enqueueForTenant(ctx, tx, tenantID, template, payload, template, dedupe)
	return err
}
