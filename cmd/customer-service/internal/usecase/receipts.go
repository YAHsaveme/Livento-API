package usecase

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/mail"
	"strings"
	"time"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/cmd/customer-service/internal/repository"
)

// Receipts (OC3 ADR-005): render pending receipts into immutable PDFs, issue them with their e-mails in one
// transaction, and serve them to authorized readers. Settlement never waits for any of this.

// ReceiptRenderer turns a frozen snapshot plus the issuer identity into PDF bytes. It must be deterministic (the same
// input gives the same bytes) and never fetch anything. Implemented by pkg/receiptpdf.
type ReceiptRenderer interface {
	Render(snapshot, issuer []byte) ([]byte, error)
	Version() string
}

type ReceiptStore interface {
	ClaimDueReceipts(ctx context.Context, limit int, lease time.Duration) ([]repository.ClaimedReceipt, error)
	MarkReceiptRenderFailed(ctx context.Context, id string, attempts int, next time.Time, reason string) error
	IssueReceipt(ctx context.Context, id string, attempts int, issuer, pdf []byte, rendererVersion string, financeEmails []string) (int, error)
	ListReceipts(ctx context.Context, tenantID, userID string, limit, offset int) ([]domain.Receipt, error)
	ReadReceiptPDF(ctx context.Context, tenantID, userID, receiptID string) (domain.Receipt, error)
	ReadReceiptForAdmin(ctx context.Context, actor domain.FinanceActor, receiptID string) (domain.Receipt, error)
	ReceiptForEmail(ctx context.Context, receiptID, recipientUserID, toEmail string) (domain.Receipt, bool, error)
}

// ReceiptIssuer is the seller identity printed on receipts. Only configuration supplies it (LIVENTO_RECEIPT_ISSUER_*);
// nothing is invented. Name and ContactEmail are required; the rest is printed only when set.
type ReceiptIssuer struct {
	Name         string `json:"name"`
	ContactEmail string `json:"contact_email"`
	Website      string `json:"website,omitempty"`
	Address      string `json:"address,omitempty"`
	TaxCode      string `json:"tax_code,omitempty"`
}

func (i ReceiptIssuer) complete() bool {
	addr, err := mail.ParseAddress(i.ContactEmail)
	return strings.TrimSpace(i.Name) != "" && err == nil && addr.Address == i.ContactEmail
}

type ReceiptsConfig struct {
	Enabled       bool          // LIVENTO_RECEIPTS_ENABLED: render, issue and e-mail
	Issuer        ReceiptIssuer // LIVENTO_RECEIPT_ISSUER_NAME / _CONTACT_EMAIL / _WEBSITE / _ADDRESS / _TAX_CODE
	FinanceEmails []string      // LIVENTO_RECEIPT_FINANCE_EMAILS: team mailboxes that receive every receipt
	Interval      time.Duration // worker tick (default 30s)
	Lease         time.Duration // render lease (default 2m)
	MaxBackoff    time.Duration // retry cap (default 30m)
}

type Receipts struct {
	store    ReceiptStore
	renderer ReceiptRenderer
	cfg      ReceiptsConfig
	finance  map[string]bool
}

func NewReceipts(store ReceiptStore, renderer ReceiptRenderer, cfg ReceiptsConfig) *Receipts {
	if cfg.Interval <= 0 {
		cfg.Interval = 30 * time.Second
	}
	if cfg.Lease <= 0 {
		cfg.Lease = 2 * time.Minute
	}
	if cfg.MaxBackoff <= 0 {
		cfg.MaxBackoff = 30 * time.Minute
	}
	finance := map[string]bool{}
	var mailboxes []string
	for _, raw := range cfg.FinanceEmails {
		addr, err := mail.ParseAddress(strings.TrimSpace(raw))
		if err == nil && addr.Address == strings.TrimSpace(raw) && !finance[strings.ToLower(addr.Address)] {
			finance[strings.ToLower(addr.Address)] = true
			mailboxes = append(mailboxes, addr.Address)
		}
	}
	cfg.FinanceEmails = mailboxes
	return &Receipts{store: store, renderer: renderer, cfg: cfg, finance: finance}
}

// Ready says whether receipts can be issued; the reason names the missing prerequisite.
func (r *Receipts) Ready() (bool, string) {
	switch {
	case !r.cfg.Enabled:
		return false, "receipts_disabled"
	case r.renderer == nil:
		return false, "renderer_missing"
	case !r.cfg.Issuer.complete():
		return false, "issuer_identity_missing"
	}
	return true, ""
}

func (r *Receipts) RunWorker(ctx context.Context) {
	ticker := time.NewTicker(r.cfg.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r.WorkOnce(ctx)
		}
	}
}

func (r *Receipts) backoff(attempts int) time.Duration {
	d := time.Minute
	for i := 1; i < attempts && d < r.cfg.MaxBackoff; i++ {
		d *= 2
	}
	return min(d, r.cfg.MaxBackoff)
}

// WorkOnce renders and issues the due receipts. Without every prerequisite it does nothing: receipts stay pending and
// are issued later, never with an invented issuer.
func (r *Receipts) WorkOnce(ctx context.Context) int {
	if ok, reason := r.Ready(); !ok {
		slog.Debug("receipt worker idle", "reason", reason)
		return 0
	}
	issuer, err := json.Marshal(r.cfg.Issuer)
	if err != nil {
		return 0
	}
	claimed, err := r.store.ClaimDueReceipts(ctx, 10, r.cfg.Lease)
	if err != nil {
		slog.Warn("receipt claim failed", "error_kind", "claim_receipts")
		return 0
	}
	issued := 0
	for _, c := range claimed {
		pdf, err := r.renderer.Render(c.Snapshot, issuer)
		if err != nil || len(pdf) == 0 {
			_ = r.store.MarkReceiptRenderFailed(ctx, c.ID, c.Attempts, time.Now().Add(r.backoff(c.Attempts)), "render_failed")
			slog.Warn("receipt render failed", "receipt_id", c.ID, "attempts", c.Attempts)
			continue
		}
		if _, err := r.store.IssueReceipt(ctx, c.ID, c.Attempts, issuer, pdf, r.renderer.Version(), r.cfg.FinanceEmails); err != nil {
			slog.Warn("receipt issue failed", "receipt_id", c.ID, "error_kind", "issue_receipt")
			continue
		}
		issued++
	}
	return issued
}

func (r *Receipts) List(ctx context.Context, tenantID, userID string, limit, offset int) ([]domain.Receipt, error) {
	if !validUUID(tenantID) || !validUUID(userID) || limit < 1 || limit > 101 || offset < 0 || offset > 100_000 {
		return nil, domain.ErrInvalidInput
	}
	return r.store.ListReceipts(ctx, tenantID, userID, limit, offset)
}

func (r *Receipts) PDF(ctx context.Context, tenantID, userID, receiptID string) (domain.Receipt, error) {
	if !validUUID(tenantID) || !validUUID(userID) || !validUUID(receiptID) {
		return domain.Receipt{}, domain.ErrNotFound
	}
	return r.store.ReadReceiptPDF(ctx, tenantID, userID, receiptID)
}

func (r *Receipts) AdminPDF(ctx context.Context, actor domain.FinanceActor, receiptID string) (domain.Receipt, error) {
	if !validUUID(actor.Subject) || !validUUID(receiptID) {
		return domain.Receipt{}, domain.ErrInvalidInput
	}
	return r.store.ReadReceiptForAdmin(ctx, actor, receiptID)
}

// IsReceiptTemplate names the outbox templates that carry a receipt PDF.
func IsReceiptTemplate(template string) bool {
	return template == domain.ReceiptKindPayment || template == domain.ReceiptKindRefund
}

// AttachmentFor is the send-time hook of the e-mail worker for receipt messages. It re-checks that the receipt is
// issued and intact and that the recipient is still eligible; ok=false means "do not send" (the row is cancelled).
func (r *Receipts) AttachmentFor(ctx context.Context, email domain.SystemEmail) (filename string, pdf []byte, ok bool, err error) {
	receiptID, _ := email.Payload["receipt_id"].(string)
	if !validUUID(receiptID) {
		return "", nil, false, nil
	}
	recipient := strings.TrimSpace(email.RecipientUserID)
	if recipient == "" && !r.finance[strings.ToLower(email.ToEmail)] {
		return "", nil, false, nil // a finance mailbox removed from configuration no longer receives receipts
	}
	rc, eligible, err := r.store.ReceiptForEmail(ctx, receiptID, recipient, email.ToEmail)
	if err != nil || !eligible {
		return "", nil, false, err
	}
	return "LIVENTO-" + rc.Number + ".pdf", rc.PDF, true, nil
}
