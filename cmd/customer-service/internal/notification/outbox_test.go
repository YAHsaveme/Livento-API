package notification

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

// fakeQueue records what the notifier asks to be queued, and can be made to fail.
type fakeQueue struct {
	recipients []domain.EmailRecipient
	queued     []domain.NewSystemEmail
	lookupErr  error
	enqueueErr error
}

func (f *fakeQueue) LookupRecipients(context.Context, pgx.Tx, string, bool) ([]domain.EmailRecipient, error) {
	if f.lookupErr != nil {
		return nil, f.lookupErr
	}
	return f.recipients, nil
}

func (f *fakeQueue) Enqueue(_ context.Context, _ pgx.Tx, email domain.NewSystemEmail) error {
	if f.enqueueErr != nil {
		return f.enqueueErr
	}
	f.queued = append(f.queued, email)
	return nil
}

func (f *fakeQueue) ReclaimExpiredLeases(context.Context, time.Time) (int64, error) { return 0, nil }
func (f *fakeQueue) ClaimDueEmails(context.Context, time.Time, time.Duration, int) ([]domain.SystemEmail, error) {
	return nil, nil
}
func (f *fakeQueue) IsClaimValid(context.Context, string, int) (bool, error) {
	return true, nil
}
func (f *fakeQueue) MarkSent(context.Context, string, int, time.Time) (bool, error) {
	return false, nil
}
func (f *fakeQueue) MarkAttempt(context.Context, string, int, bool, time.Time, string) (bool, error) {
	return false, nil
}
func (f *fakeQueue) CancelForRecipient(context.Context, string, string) (int64, error) { return 0, nil }
func (f *fakeQueue) DeleteTerminalBefore(context.Context, time.Time) (int64, error)    { return 0, nil }

func paidOrder() domain.PaymentOrder {
	paidAt := time.Date(2026, 10, 17, 9, 30, 0, 0, time.UTC)
	grantedAt := paidAt.Add(time.Minute)
	return domain.PaymentOrder{
		ID: "order-1", TenantID: "tenant-1", PlanCode: "Gói 3 tháng",
		ProviderOrderID: "600000123", AmountVND: 1_500_000, PaidAt: &paidAt,
		CreditGrantMS: 90 * 60 * 1000, CreditGrantedAt: &grantedAt,
	}
}

// Every recipient of the tenant gets a message, and each message is addressed to that person only.
func TestPaymentSettledQueuesOneMessagePerRecipient(t *testing.T) {
	queue := &fakeQueue{recipients: []domain.EmailRecipient{
		{UserID: "u-owner", Email: "owner@example.test", Role: "owner"},
		{UserID: "u-admin", Email: "admin@example.test", Role: "admin"},
	}}
	notifier := NewOutboxNotifier(queue, true)

	if err := notifier.PaymentSettled(context.Background(), nil, paidOrder()); err != nil {
		t.Fatal(err)
	}
	if len(queue.queued) != 2 {
		t.Fatalf("two recipients get two messages, got %d", len(queue.queued))
	}
	for _, email := range queue.queued {
		if email.Template != domain.TemplatePaymentReceived {
			t.Fatalf("wrong template: %q", email.Template)
		}
		if email.TenantID != "tenant-1" {
			t.Fatalf("the message must carry its tenant: %q", email.TenantID)
		}
		if !strings.Contains(email.DedupeKey, email.RecipientUserID) {
			t.Fatalf("the dedupe key must name the recipient, got %q", email.DedupeKey)
		}
	}
	if queue.queued[0].DedupeKey == queue.queued[1].DedupeKey {
		t.Fatal("two recipients share an event but must never share a dedupe key")
	}
	if queue.queued[0].ToEmail != "owner@example.test" {
		t.Fatalf("the queue row must already hold the address: %q", queue.queued[0].ToEmail)
	}
}

// The same event queued twice must produce the same key, so the database can absorb the replay.
func TestDedupeKeyIsStableForTheSameEventAndRecipient(t *testing.T) {
	queue := &fakeQueue{recipients: []domain.EmailRecipient{{UserID: "u-owner", Email: "o@example.test", Role: "owner"}}}
	notifier := NewOutboxNotifier(queue, false)
	order := paidOrder()

	if err := notifier.PaymentSettled(context.Background(), nil, order); err != nil {
		t.Fatal(err)
	}
	first := queue.queued[0].DedupeKey
	if err := notifier.PaymentSettled(context.Background(), nil, order); err != nil {
		t.Fatal(err)
	}
	if second := queue.queued[1].DedupeKey; second != first {
		t.Fatalf("a replayed event must reuse its key: %q then %q", first, second)
	}
}

// "Payment received" and "credit granted" are two different messages about one order: they must never
// collapse into one another.
func TestPaymentAndCreditMessagesHaveDifferentKeys(t *testing.T) {
	queue := &fakeQueue{recipients: []domain.EmailRecipient{{UserID: "u-owner", Email: "o@example.test", Role: "owner"}}}
	notifier := NewOutboxNotifier(queue, false)
	order := paidOrder()

	if err := notifier.PaymentSettled(context.Background(), nil, order); err != nil {
		t.Fatal(err)
	}
	if err := notifier.CreditGranted(context.Background(), nil, order); err != nil {
		t.Fatal(err)
	}
	if len(queue.queued) != 2 || queue.queued[0].DedupeKey == queue.queued[1].DedupeKey {
		t.Fatalf("one order can produce two distinct messages, got %d", len(queue.queued))
	}
	if queue.queued[1].Template != domain.TemplateCreditGranted {
		t.Fatalf("the second message is the credit notice, got %q", queue.queued[1].Template)
	}
}

// The port's contract: a failure to record the intent must reach the caller so the settlement rolls
// back. Swallowing it would tell a customer about money the platform did not take.
func TestAFailureToQueueIsReportedNotSwallowed(t *testing.T) {
	queue := &fakeQueue{
		recipients: []domain.EmailRecipient{{UserID: "u-owner", Email: "o@example.test", Role: "owner"}},
		enqueueErr: errors.New("outbox unavailable"),
	}
	notifier := NewOutboxNotifier(queue, false)

	if err := notifier.PaymentSettled(context.Background(), nil, paidOrder()); err == nil {
		t.Fatal("a settlement without its notification intent must fail")
	}
	if err := notifier.CreditGranted(context.Background(), nil, paidOrder()); err == nil {
		t.Fatal("a credit grant without its notification intent must fail")
	}
}

func TestARecipientLookupFailureIsReported(t *testing.T) {
	queue := &fakeQueue{lookupErr: errors.New("database is down")}
	if err := NewOutboxNotifier(queue, false).PaymentSettled(context.Background(), nil, paidOrder()); err == nil {
		t.Fatal("a lookup failure must fail the settlement rather than queue nothing")
	}
}

// A tenant with nobody to tell is not an error: the settlement still has to commit.
func TestNoRecipientsIsNotAFailure(t *testing.T) {
	queue := &fakeQueue{}
	if err := NewOutboxNotifier(queue, false).PaymentSettled(context.Background(), nil, paidOrder()); err != nil {
		t.Fatalf("a tenant with no address must not block a settlement: %v", err)
	}
	if len(queue.queued) != 0 {
		t.Fatalf("nothing should be queued, got %d", len(queue.queued))
	}
}

// The credit notice reports the frozen amount, in the unit the template renders.
func TestCreditNoticeCarriesTheFrozenAmount(t *testing.T) {
	queue := &fakeQueue{recipients: []domain.EmailRecipient{{UserID: "u-owner", Email: "o@example.test", Role: "owner"}}}
	if err := NewOutboxNotifier(queue, false).CreditGranted(context.Background(), nil, paidOrder()); err != nil {
		t.Fatal(err)
	}
	minutes, ok := queue.queued[0].Payload["credit_minutes"].(int64)
	if !ok || minutes != 90 {
		t.Fatalf("the notice must carry the frozen grant in minutes, got %v", queue.queued[0].Payload["credit_minutes"])
	}

	// Integration assertion: rendering what CreditGranted actually produces must show the minutes,
	// and never double-divide them down to zero.
	_, body, err := Render(queue.queued[0].Template, queue.queued[0].Payload)
	if err != nil {
		t.Fatalf("render failed: %v", err)
	}
	if !strings.Contains(body, "Phút live được cộng</td>") || !strings.Contains(body, ">90 phút</td>") {
		t.Fatalf("rendered email must state the credit added as 90 phút, got:\n%s", body)
	}
	if strings.Contains(body, ">0 phút</td>") {
		t.Fatalf("double-division defect detected: email rendered '0 phút':\n%s", body)
	}
}

// A message written before the order was paid must still render: a missing timestamp becomes the
// honest unknown marker rather than a zero date or an empty line.
func TestAMessageWithoutTimestampsStillRenders(t *testing.T) {
	queue := &fakeQueue{recipients: []domain.EmailRecipient{{UserID: "u-owner", Email: "o@example.test", Role: "owner"}}}
	order := paidOrder()
	order.PaidAt = nil
	order.CreditGrantedAt = nil
	if err := NewOutboxNotifier(queue, false).PaymentSettled(context.Background(), nil, order); err != nil {
		t.Fatal(err)
	}
	for _, email := range queue.queued {
		if _, body, err := Render(email.Template, email.Payload); err != nil || body == "" {
			t.Fatalf("a message without a timestamp must still be deliverable: %v", err)
		}
	}
}

// WalletExpiring reports how many recipients have the reminder queued, so the caller can roll back when it is 0.
func TestWalletExpiringReportsRecipientCount(t *testing.T) {
	queue := &fakeQueue{}
	if n, err := NewOutboxNotifier(queue, false).WalletExpiring(context.Background(), nil, "tenant-1", "2026-11-10", nil); err != nil || n != 0 {
		t.Fatalf("no recipients: n=%d err=%v", n, err)
	}
	queue.recipients = []domain.EmailRecipient{{UserID: "u1", Email: "a@example.test"}}
	if n, err := NewOutboxNotifier(queue, false).WalletExpiring(context.Background(), nil, "tenant-1", "2026-11-10", nil); err != nil || n != 1 || len(queue.queued) != 1 {
		t.Fatalf("one recipient: n=%d err=%v queued=%d", n, err, len(queue.queued))
	}
}
