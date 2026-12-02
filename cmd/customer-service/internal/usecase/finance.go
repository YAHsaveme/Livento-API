package usecase

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

// Finance commands (OC3 ADR-003/004/006/009). Operators are authenticated by the HTTP layer (admincommand); this layer
// validates every input strictly and fails closed. Nothing here can mark money as received without bank evidence and
// a second operator.

type FinanceStore interface {
	ProposeClaim(ctx context.Context, actor domain.FinanceActor, idempotencyKey string, requestHash []byte, in domain.ManualClaimInput) (domain.ManualClaim, bool, error)
	ApproveClaim(ctx context.Context, actor domain.FinanceActor, claimID string) (domain.ManualClaim, error)
	RejectClaim(ctx context.Context, actor domain.FinanceActor, claimID, reason string) (domain.ManualClaim, error)
	GetClaim(ctx context.Context, id string) (domain.ManualClaim, error)
	UploadEvidence(ctx context.Context, actor domain.FinanceActor, in domain.EvidenceUpload, retentionYears int) (domain.EvidenceDocument, error)
	ReadEvidence(ctx context.Context, actor domain.FinanceActor, id string) (domain.EvidenceDocument, error)
	LinkEvidence(ctx context.Context, actor domain.FinanceActor, documentID, targetKind, targetID string) error
	SetTenantClassification(ctx context.Context, actor domain.FinanceActor, tenantID, classification, reason string, expectedVersion int64) (int64, error)
	ResolveReviewItem(ctx context.Context, actor domain.FinanceActor, id, resolution string) error
}

type FinanceConfig struct {
	ClaimsEnabled         bool             // LIVENTO_FINANCE_MANUAL_CLAIMS_ENABLED
	EvidenceEnabled       bool             // LIVENTO_FINANCE_EVIDENCE_ENABLED
	ApprovedBeneficiaries map[string]bool  // LIVENTO_FINANCE_APPROVED_BENEFICIARY_ACCOUNTS (normalized)
	RetentionYears        int              // LIVENTO_FINANCE_EVIDENCE_RETENTION_YEARS (default 10, minimum 5)
	Now                   func() time.Time // test seam
}

type Finance struct {
	store FinanceStore
	cfg   FinanceConfig
}

const (
	MaxEvidenceBytes  = 10 << 20
	maxClaimAmountVND = 10_000_000_000
	maxBankTimeAge    = 400 * 24 * time.Hour
	bankTimeSkew      = 5 * time.Minute
)

func NewFinance(store FinanceStore, cfg FinanceConfig) *Finance {
	if cfg.RetentionYears < 5 {
		cfg.RetentionYears = 10
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Finance{store: store, cfg: cfg}
}

func validUUID(s string) bool {
	id, err := uuid.Parse(s)
	return err == nil && id != uuid.Nil && id.String() == s
}

// cleanText rejects control characters (log/report injection) and enforces a length in runes.
func cleanText(s string, minLen, maxLen int) (string, bool) {
	s = strings.TrimSpace(s)
	n := utf8.RuneCountInString(s)
	if !utf8.ValidString(s) || n < minLen || n > maxLen {
		return "", false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return "", false
		}
	}
	return s, true
}

func (f *Finance) actorOK(a domain.FinanceActor) bool {
	return validUUID(a.Subject) && validUUID(a.Session)
}

// ProposeClaim validates and records a bank-statement claim. The LIVENTO-side account on the statement (receiving for a
// settlement, sending for a refund) must be an approved beneficiary; with no approved list nothing can be proposed.
func (f *Finance) ProposeClaim(ctx context.Context, a domain.FinanceActor, idempotencyKey string, in domain.ManualClaimInput) (domain.ManualClaim, bool, error) {
	if !f.cfg.ClaimsEnabled {
		return domain.ManualClaim{}, false, domain.ErrFinanceDisabled
	}
	if !f.actorOK(a) || !validUUID(idempotencyKey) || (in.Kind != "settlement" && in.Kind != "refund") || !validUUID(in.OrderID) ||
		!validUUID(in.EvidenceDocumentID) || in.AmountVND < 1 || in.AmountVND > maxClaimAmountVND || in.BankEffectiveAt.IsZero() {
		return domain.ManualClaim{}, false, domain.ErrInvalidInput
	}
	now := f.cfg.Now()
	if in.BankEffectiveAt.After(now.Add(bankTimeSkew)) || in.BankEffectiveAt.Before(now.Add(-maxBankTimeAge)) {
		return domain.ManualClaim{}, false, fmt.Errorf("%w: bank time outside the accepted window", domain.ErrInvalidInput)
	}
	var ok bool
	if in.BankReference, ok = cleanText(in.BankReference, 1, 120); !ok {
		return domain.ManualClaim{}, false, domain.ErrInvalidInput
	}
	for _, field := range []*string{&in.CounterpartyName, &in.CounterpartyBank} {
		if *field, ok = cleanText(*field, 0, 200); !ok {
			return domain.ManualClaim{}, false, domain.ErrInvalidInput
		}
	}
	if in.Note, ok = cleanText(in.Note, 0, 500); !ok {
		return domain.ManualClaim{}, false, domain.ErrInvalidInput
	}
	account := domain.NormalizeAccount(in.BeneficiaryAccount)
	if len(account) < 6 || len(account) > 34 || len(domain.NormalizeAccount(in.CounterpartyAccount)) > 34 {
		return domain.ManualClaim{}, false, domain.ErrInvalidInput
	}
	if domain.MatchBeneficiary(account, f.cfg.ApprovedBeneficiaries) != domain.BeneficiaryMatched {
		return domain.ManualClaim{}, false, domain.ErrBeneficiaryNotMatched
	}
	in.BeneficiaryAccount = account
	in.CounterpartyAccount = domain.NormalizeAccount(in.CounterpartyAccount)
	in.BankEffectiveAt = in.BankEffectiveAt.UTC().Truncate(time.Second)
	canonical, err := json.Marshal(in) // normalized input: a replay must send the same facts
	if err != nil {
		return domain.ManualClaim{}, false, err
	}
	sum := sha256.Sum256(canonical)
	return f.store.ProposeClaim(ctx, a, idempotencyKey, sum[:], in)
}

func (f *Finance) ApproveClaim(ctx context.Context, a domain.FinanceActor, claimID string) (domain.ManualClaim, error) {
	if !f.cfg.ClaimsEnabled {
		return domain.ManualClaim{}, domain.ErrFinanceDisabled
	}
	if !f.actorOK(a) || !validUUID(claimID) {
		return domain.ManualClaim{}, domain.ErrInvalidInput
	}
	return f.store.ApproveClaim(ctx, a, claimID)
}

func (f *Finance) RejectClaim(ctx context.Context, a domain.FinanceActor, claimID, reason string) (domain.ManualClaim, error) {
	if !f.cfg.ClaimsEnabled {
		return domain.ManualClaim{}, domain.ErrFinanceDisabled
	}
	reason, ok := cleanText(reason, 3, 300)
	if !f.actorOK(a) || !validUUID(claimID) || !ok {
		return domain.ManualClaim{}, domain.ErrInvalidInput
	}
	return f.store.RejectClaim(ctx, a, claimID, reason)
}

func (f *Finance) GetClaim(ctx context.Context, a domain.FinanceActor, claimID string) (domain.ManualClaim, error) {
	if !f.cfg.ClaimsEnabled {
		return domain.ManualClaim{}, domain.ErrFinanceDisabled
	}
	if !f.actorOK(a) || !validUUID(claimID) {
		return domain.ManualClaim{}, domain.ErrInvalidInput
	}
	return f.store.GetClaim(ctx, claimID)
}

var evidenceKinds = map[string]bool{"bank_statement": true, "bank_transfer_screenshot": true, "provider_report": true, "customer_consent": true,
	"quote_or_order_confirmation": true, "other": true}

const xlsxMediaType = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"

// sniffMatches checks the leading bytes against the declared media type: a declared PDF must be a PDF.
func sniffMatches(mediaType string, content []byte) bool {
	switch mediaType {
	case "application/pdf":
		return bytes.HasPrefix(content, []byte("%PDF-"))
	case "image/png":
		return bytes.HasPrefix(content, []byte("\x89PNG\r\n\x1a\n"))
	case "image/jpeg":
		return bytes.HasPrefix(content, []byte("\xff\xd8\xff"))
	case xlsxMediaType:
		return bytes.HasPrefix(content, []byte("PK\x03\x04"))
	case "text/csv":
		return utf8.Valid(content) && !bytes.ContainsRune(content, 0)
	}
	return false
}

// SanitizeFilename keeps the base name, without path separators or control characters, at most 200 runes.
func SanitizeFilename(name string) (string, bool) {
	name = strings.ReplaceAll(name, "\\", "/")
	name = path.Base(strings.TrimSpace(name))
	if name == "." || name == "/" || name == ".." {
		return "", false
	}
	return cleanText(name, 1, 200)
}

func (f *Finance) UploadEvidence(ctx context.Context, a domain.FinanceActor, in domain.EvidenceUpload) (domain.EvidenceDocument, error) {
	if !f.cfg.EvidenceEnabled {
		return domain.EvidenceDocument{}, domain.ErrFinanceDisabled
	}
	var ok bool
	if !f.actorOK(a) || !evidenceKinds[in.Kind] || len(in.Content) == 0 || len(in.Content) > MaxEvidenceBytes || !sniffMatches(in.MediaType, in.Content) ||
		(in.TenantID != "" && !validUUID(in.TenantID)) || (in.RedactionOf != "" && !validUUID(in.RedactionOf)) {
		return domain.EvidenceDocument{}, domain.ErrInvalidInput
	}
	if in.OriginalFilename, ok = SanitizeFilename(in.OriginalFilename); !ok {
		return domain.EvidenceDocument{}, domain.ErrInvalidInput
	}
	if in.Description, ok = cleanText(in.Description, 0, 300); !ok {
		return domain.EvidenceDocument{}, domain.ErrInvalidInput
	}
	return f.store.UploadEvidence(ctx, a, in, f.cfg.RetentionYears)
}

func (f *Finance) ReadEvidence(ctx context.Context, a domain.FinanceActor, id string) (domain.EvidenceDocument, error) {
	if !f.cfg.EvidenceEnabled {
		return domain.EvidenceDocument{}, domain.ErrFinanceDisabled
	}
	if !f.actorOK(a) || !validUUID(id) {
		return domain.EvidenceDocument{}, domain.ErrInvalidInput
	}
	return f.store.ReadEvidence(ctx, a, id)
}

var evidenceTargets = map[string]bool{"order": true, "movement": true, "claim": true, "tenant": true, "review_item": true}

func (f *Finance) LinkEvidence(ctx context.Context, a domain.FinanceActor, documentID, targetKind, targetID string) error {
	if !f.cfg.EvidenceEnabled {
		return domain.ErrFinanceDisabled
	}
	if !f.actorOK(a) || !validUUID(documentID) || !evidenceTargets[targetKind] || !validUUID(targetID) {
		return domain.ErrInvalidInput
	}
	return f.store.LinkEvidence(ctx, a, documentID, targetKind, targetID)
}

var classifications = map[string]bool{"customer": true, "internal": true, "test": true, "demo": true}

func (f *Finance) SetTenantClassification(ctx context.Context, a domain.FinanceActor, tenantID, classification, reason string, expectedVersion int64) (int64, error) {
	reason, ok := cleanText(reason, 5, 300)
	if !f.actorOK(a) || !validUUID(tenantID) || !classifications[classification] || !ok || expectedVersion < 0 {
		return 0, domain.ErrInvalidInput
	}
	return f.store.SetTenantClassification(ctx, a, tenantID, classification, reason, expectedVersion)
}

func (f *Finance) ResolveReviewItem(ctx context.Context, a domain.FinanceActor, id, resolution string) error {
	resolution, ok := cleanText(resolution, 3, 300)
	if !f.actorOK(a) || !validUUID(id) || !ok {
		return domain.ErrInvalidInput
	}
	return f.store.ResolveReviewItem(ctx, a, id, resolution)
}
