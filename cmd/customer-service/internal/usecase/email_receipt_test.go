package usecase

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/pkg/mailer"
)

// OC3 ADR-005: a receipt e-mail carries the stored PDF, and only after the send-time re-check. Synthetic data only.

type attachmentSender struct {
	mu   sync.Mutex
	sent []mailer.Attachment
}

func (s *attachmentSender) SendEmailContext(ctx context.Context, to []string, subject, body string) error {
	a, _ := mailer.AttachmentFrom(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, a)
	return nil
}

func receiptEmail(id string) domain.SystemEmail {
	e := dueEmail(id)
	e.Template = domain.ReceiptKindPayment
	e.Payload = map[string]any{"receipt_id": "7a000000-0000-4000-8000-0000000000f1", "receipt_number": "LVT-RC-2026-000001", "amount_vnd": int64(499000)}
	return e
}

func receiptWorker(outbox *fakeOutbox, sender EmailSender, hook func(context.Context, domain.SystemEmail) (string, []byte, bool, error)) *EmailOutboxWorker {
	return NewEmailOutboxWorker(outbox, sender, EmailOutboxConfig{Interval: time.Millisecond, Lease: time.Minute, SendTimeout: time.Second,
		MaxAttempts: 5, MaxPerTick: 10, RetentionDays: 30, ReceiptAttachments: hook})
}

func TestReceiptMessageCarriesTheStoredPDF(t *testing.T) {
	outbox := newFakeOutbox(receiptEmail("r1"))
	sender := &attachmentSender{}
	receiptWorker(outbox, sender, func(context.Context, domain.SystemEmail) (string, []byte, bool, error) {
		return "LIVENTO-LVT-RC-2026-000001.pdf", []byte("%PDF-1.4 TEST"), true, nil
	}).RunOnce(context.Background())
	if len(sender.sent) != 1 || sender.sent[0].Filename != "LIVENTO-LVT-RC-2026-000001.pdf" || sender.sent[0].ContentType != "application/pdf" {
		t.Fatalf("the PDF is attached: %+v", sender.sent)
	}
	if outbox.statusOf("r1") != domain.SystemEmailSent {
		t.Fatal("sent and marked")
	}
}

func TestIneligibleOrUnhookedReceiptMessagesAreClosedNotSent(t *testing.T) {
	for name, hook := range map[string]func(context.Context, domain.SystemEmail) (string, []byte, bool, error){
		"ineligible": func(context.Context, domain.SystemEmail) (string, []byte, bool, error) { return "", nil, false, nil },
		"no hook":    nil,
	} {
		outbox := newFakeOutbox(receiptEmail("r1"))
		sender := &attachmentSender{}
		receiptWorker(outbox, sender, hook).RunOnce(context.Background())
		if len(sender.sent) != 0 || outbox.statusOf("r1") != domain.SystemEmailDead {
			t.Fatalf("%s: never sent, closed as dead: sent=%d status=%s", name, len(sender.sent), outbox.statusOf("r1"))
		}
	}
}

func TestReceiptLookupFailureIsRetriedNotSent(t *testing.T) {
	outbox := newFakeOutbox(receiptEmail("r1"))
	sender := &attachmentSender{}
	receiptWorker(outbox, sender, func(context.Context, domain.SystemEmail) (string, []byte, bool, error) {
		return "", nil, false, errors.New("database unavailable")
	}).RunOnce(context.Background())
	if len(sender.sent) != 0 || outbox.statusOf("r1") != domain.SystemEmailPending {
		t.Fatalf("a transient lookup failure keeps the message for a retry: %s", outbox.statusOf("r1"))
	}
}

func TestNonReceiptMessagesNeverCarryAnAttachment(t *testing.T) {
	outbox := newFakeOutbox(dueEmail("e1"))
	sender := &attachmentSender{}
	receiptWorker(outbox, sender, func(context.Context, domain.SystemEmail) (string, []byte, bool, error) {
		t.Fatal("the hook is only for receipt templates")
		return "", nil, false, nil
	}).RunOnce(context.Background())
	if len(sender.sent) != 1 || sender.sent[0].Filename != "" {
		t.Fatalf("ordinary messages are unchanged: %+v", sender.sent)
	}
}
