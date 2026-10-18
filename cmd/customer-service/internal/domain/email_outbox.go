package domain

import (
	"errors"
	"time"
)

// EnvEmailOutboxIncludeAdmins is the config flag that widens the recipient list of a tenant-level
// email from the owner to owners and admins.
const EnvEmailOutboxIncludeAdmins = "EMAIL_OUTBOX_INCLUDE_ADMINS"

// SystemEmailStatus is the lifecycle of one queued system email. There is no terminal "failed"
// state: a send error either becomes retryable (back to pending with a later next_attempt_at) or,
// once the attempts are spent, dead. A row is only ever cancelled by an explicit request (a data
// deletion), never by a delivery error.
type SystemEmailStatus string

const (
	SystemEmailPending   SystemEmailStatus = "pending"
	SystemEmailSending   SystemEmailStatus = "sending"
	SystemEmailSent      SystemEmailStatus = "sent"
	SystemEmailDead      SystemEmailStatus = "dead"
	SystemEmailCancelled SystemEmailStatus = "cancelled"
)

// Template names. "Low" and "exhausted" are deliberately different templates with different dedupe
// keys so one can never overwrite the other.
const (
	TemplateCreditGranted   = "credit_granted"
	TemplatePaymentReceived = "payment_received"
	TemplateBalanceLow      = "balance_low"
	TemplateCreditExhausted = "credit_exhausted"
	TemplateSessionEnded    = "session_ended"
)

// UnknownValue is rendered wherever a value could not be measured. An unmeasured number is never
// printed as 0, which would be a claim about the customer's balance (BR-ANALYTICS-001).
const UnknownValue = "chưa có dữ liệu"

// ErrUnknownTemplate is returned for a template name that has no renderer.
var ErrUnknownTemplate = errors.New("unknown email template")

// SystemEmail is one queued system email.
type SystemEmail struct {
	ID              string
	TenantID        string
	RecipientUserID string
	ToEmail         string
	Template        string
	Locale          string
	Payload         map[string]any
	DedupeKey       string
	Status          SystemEmailStatus
	// Attempts is also the lease token: ClaimDueEmails increments it, and every result write compares
	// the value the claim returned, so a stale worker cannot resolve a newer claim.
	Attempts      int
	NextAttemptAt time.Time
	LockedUntil   *time.Time
	LastError     string
	CreatedAt     time.Time
	SentAt        *time.Time
}

// EmailRecipient is one resolved destination for a tenant-level email.
type EmailRecipient struct {
	UserID string
	Email  string
	Role   string
}

// NewSystemEmail is the intent a producer records. TenantID and RecipientUserID may be empty: some
// system email belongs to no tenant.
type NewSystemEmail struct {
	TenantID        string
	RecipientUserID string
	ToEmail         string
	Template        string
	Payload         map[string]any
	DedupeKey       string
}
