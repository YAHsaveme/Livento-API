package domain

import (
	"errors"
	"strings"
	"time"
)

// Finance foundation (OC3 ADR-001..ADR-010, migration 000121). The closed value sets below are mirrored by CHECK
// constraints; changing one needs a migration.
const (
	ProvenancePayOSWebhook   = "payos_webhook"
	ProvenancePayOSReconcile = "payos_reconcile"
	ProvenanceMoMoIPN        = "momo_ipn"
	ProvenanceBankStatement  = "bank_statement_reconciliation"

	EffectiveProviderSigned = "provider_signed"
	EffectiveBankStatement  = "bank_statement"
	EffectiveRecordedAt     = "recorded_at_fallback"

	BeneficiaryMatched    = "matched"
	BeneficiaryMismatched = "mismatched"
	BeneficiaryUnknown    = "unknown"

	ChannelBankTransfer = "bank_transfer"

	ReceiptKindPayment = "payment_receipt"
	ReceiptKindRefund  = "refund_notice"
)

// SettlementEvidence is what the bank or provider reported about the money movement behind a callback. It is stored
// on the movement; the full receiving and paying account numbers are never stored (last four characters only).
type SettlementEvidence struct {
	Provenance          string
	EffectiveAt         *time.Time // when the money moved, per the bank/provider
	EffectiveAtRaw      string     // as reported, e.g. "2026-11-06 10:15:00"
	BeneficiaryAccount  string     // receiving account as reported (compared, then reduced to its last four)
	BeneficiaryMatch    string     // decided by the usecase against the approved beneficiary accounts
	CounterpartyName    string     // payer as printed by the bank (finance-only)
	CounterpartyAccount string
	CounterpartyBank    string
	ClaimID             string // manual bank-statement claim that produced the movement
	RecordedBy          string // proposer (manual) or system actor (provider)
	ApprovedBy          string // second operator (manual only)
	SettledDetail       string // optional detail for the money-trail "settled" event
}

// vietnam is the zone banks report local times in. Vietnam has no daylight saving time.
var vietnam = func() *time.Location {
	if loc, err := time.LoadLocation("Asia/Ho_Chi_Minh"); err == nil {
		return loc
	}
	return time.FixedZone("Asia/Ho_Chi_Minh", 7*60*60)
}()

// ParseBankLocalTime reads a bank/provider "YYYY-MM-DD HH:MM:SS" local time as Asia/Ho_Chi_Minh. Anything else is not
// a usable effective time (nil) and the caller falls back to the recording time, saying so.
func ParseBankLocalTime(raw string) *time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	t, err := time.ParseInLocation("2006-01-02 15:04:05", raw, vietnam)
	if err != nil {
		return nil
	}
	return &t
}

// NormalizeAccount keeps the letters and digits of an account number, upper-cased, so formatting never decides a match.
func NormalizeAccount(raw string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(raw) {
		if (r >= '0' && r <= '9') || (r >= 'A' && r <= 'Z') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// AccountLast4 is the only part of an account number that is ever stored.
func AccountLast4(raw string) string {
	n := NormalizeAccount(raw)
	if len(n) > 4 {
		return n[len(n)-4:]
	}
	return n
}

// MatchBeneficiary compares a reported receiving account with the operator-approved accounts. No approved list, or no
// reported account, is "unknown" — never "matched".
func MatchBeneficiary(reported string, approved map[string]bool) string {
	n := NormalizeAccount(reported)
	if n == "" || len(approved) == 0 {
		return BeneficiaryUnknown
	}
	if approved[n] {
		return BeneficiaryMatched
	}
	return BeneficiaryMismatched
}

// Manual bank-statement claims (ADR-003).
type ManualClaimInput struct {
	Kind                string    `json:"kind"`
	OrderID             string    `json:"order_id"`
	AmountVND           int64     `json:"amount_vnd"`
	BankEffectiveAt     time.Time `json:"bank_effective_at"`
	BankReference       string    `json:"bank_reference"`
	BeneficiaryAccount  string    `json:"beneficiary_account"`
	CounterpartyName    string    `json:"counterparty_name,omitempty"`
	CounterpartyAccount string    `json:"counterparty_account,omitempty"`
	CounterpartyBank    string    `json:"counterparty_bank,omitempty"`
	EvidenceDocumentID  string    `json:"evidence_document_id"`
	Note                string    `json:"note,omitempty"`
}

type ManualClaim struct {
	ID                       string     `json:"id"`
	Kind                     string     `json:"kind"`
	OrderID                  string     `json:"order_id"`
	TenantID                 string     `json:"tenant_id"`
	AmountVND                int64      `json:"amount_vnd"`
	BankEffectiveAt          time.Time  `json:"bank_effective_at"`
	BankReference            string     `json:"bank_reference"`
	BeneficiaryAccountLast4  string     `json:"beneficiary_account_last4"`
	CounterpartyName         string     `json:"counterparty_name,omitempty"`
	CounterpartyAccountLast4 string     `json:"counterparty_account_last4,omitempty"`
	CounterpartyBank         string     `json:"counterparty_bank,omitempty"`
	EvidenceDocumentID       string     `json:"evidence_document_id"`
	Note                     string     `json:"note,omitempty"`
	State                    string     `json:"state"`
	ProposedBy               string     `json:"proposed_by"`
	ProposedAt               time.Time  `json:"proposed_at"`
	DecidedBy                string     `json:"decided_by,omitempty"`
	DecidedAt                *time.Time `json:"decided_at,omitempty"`
	DecisionReason           string     `json:"decision_reason,omitempty"`
	MovementID               string     `json:"movement_id,omitempty"`
}

// FinanceActor is an operator authenticated by the owner service (admincommand.Authorize).
type FinanceActor struct {
	Subject string
	Session string
}

var (
	ErrClaimSameOperator     = errors.New("a claim must be decided by a different operator")
	ErrClaimNotProposed      = errors.New("claim is no longer proposed")
	ErrClaimIdempotency      = errors.New("idempotency key reused with a different request")
	ErrBeneficiaryNotMatched = errors.New("the receiving account is not an approved beneficiary")
	ErrFinanceDisabled       = errors.New("finance command is not enabled")
)

// ClaimStateError carries the stable reason a claim cannot be proposed or approved.
type ClaimStateError struct{ Code string }

func (e *ClaimStateError) Error() string { return "claim precondition failed: " + e.Code }

// Evidence documents (ADR-006).
type EvidenceUpload struct {
	Kind             string
	MediaType        string
	OriginalFilename string
	Description      string
	TenantID         string
	RedactionOf      string
	Content          []byte
}

type EvidenceDocument struct {
	ID               string    `json:"id"`
	Kind             string    `json:"kind"`
	MediaType        string    `json:"media_type"`
	ByteSize         int       `json:"byte_size"`
	SHA256           string    `json:"sha256"`
	OriginalFilename string    `json:"original_filename"`
	Description      string    `json:"description,omitempty"`
	TenantID         string    `json:"tenant_id,omitempty"`
	RedactionOf      string    `json:"redaction_of,omitempty"`
	UploadedBy       string    `json:"uploaded_by"`
	UploadedAt       time.Time `json:"uploaded_at"`
	RetentionUntil   string    `json:"retention_until"`
	Duplicate        bool      `json:"duplicate,omitempty"`
	Content          []byte    `json:"-"`
}

// Receipts (ADR-005).
type Receipt struct {
	ID               string     `json:"id"`
	Kind             string     `json:"kind"`
	Number           string     `json:"receipt_number"`
	OrderID          string     `json:"order_id"`
	TenantID         string     `json:"tenant_id"`
	PurchaserUserID  string     `json:"-"`
	MovementID       string     `json:"movement_id"`
	RelatedReceiptID string     `json:"related_receipt_id,omitempty"`
	Status           string     `json:"status"`
	AmountVND        int64      `json:"amount_vnd"`
	IssuedAt         *time.Time `json:"issued_at,omitempty"`
	CreatedAt        time.Time  `json:"created_at"`
	Snapshot         []byte     `json:"-"`
	PDF              []byte     `json:"-"`
	PDFSHA256        []byte     `json:"-"`
}
