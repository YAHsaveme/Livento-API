package domain

import (
	"context"
	"errors"
	"time"
)

// ChatApprovalStatus is the delivery ledger state of one manually reviewable
// chat item (P0-FB-015). "approved" on the queue item never implies delivery:
// only published means the approved event reached the approved topic.
type ChatApprovalStatus string

const (
	// ChatApprovalAwaiting: the gate sent the item to review and stored the
	// canonical approved-event payload; no decision yet.
	ChatApprovalAwaiting ChatApprovalStatus = "awaiting"
	// ChatApprovalPending: a manual approval is durably recorded (same
	// transaction as the queue decision) and the relay has not published yet.
	ChatApprovalPending ChatApprovalStatus = "pending"
	// ChatApprovalPublished: the relay published the approved event.
	ChatApprovalPublished ChatApprovalStatus = "published"
	// ChatApprovalNotDelivered: approved but never delivered, with a reason.
	ChatApprovalNotDelivered ChatApprovalStatus = "not_delivered"
)

// Reasons recorded on an approved_not_delivered queue event and ledger row.
const (
	NotDeliveredHardExpired         = "hard_expired"
	NotDeliveredSessionNotLive      = "session_not_live"
	NotDeliveredBindingInactive     = "binding_inactive"
	NotDeliveredNoCanonicalMessage  = "no_canonical_message"
	NotDeliveredMissingOriginalTime = "missing_original_time"
	// NotDeliveredItemDeleted: the reviewer (or anyone) soft-deleted the queue
	// item after approving it and before the relay published.
	NotDeliveredItemDeleted = "item_deleted"
)

const EventApprovedNotDelivered QueueEventType = "approved_not_delivered"

var (
	ErrChatApprovalNotFound    = errors.New("chat approval ledger row not found")
	ErrChatApprovalUnavailable = errors.New("durable chat approval store is unavailable")
	// ErrChatApprovalRequiresDecision: a chat item must be approved through
	// the decision endpoint, the only path that records delivery.
	ErrChatApprovalRequiresDecision = errors.New("chat message approval must use the decision endpoint")
)

// ChatApproval is the durable record that makes a manual approval publish
// exactly one approved event (deterministic ApprovedEventID) or record an
// audited non-delivery.
type ChatApproval struct {
	ID                string
	TenantID          string
	ItemID            string
	SessionID         string
	ApprovedEventID   string
	CorrelationID     string
	Platform          string
	PlatformAccountID string
	ExternalSessionID string
	// ReceivedAt is the ORIGINAL platform comment time. Hard expiry is measured
	// from it and it is never reset to the approval time.
	ReceivedAt  *time.Time
	Payload     map[string]any
	Status      ChatApprovalStatus
	Reason      string
	Attempts    int
	LastError   string
	CreatedAt   time.Time
	DecidedAt   *time.Time
	PublishedAt *time.Time
	// ItemDeleted is set by ClaimChatApprovals when the queue item was
	// soft-deleted; the relay then records not_delivered(item_deleted).
	ItemDeleted bool
}

// ChatSessionState is the live state of the business stream a comment belongs to.
type ChatSessionState struct {
	Found             bool
	Status            string
	Platform          string
	PlatformAccountID string
	ExternalSessionID string
}

// ChatApprovalDecision is the atomic result of a manual approval.
type ChatApprovalDecision struct {
	// Approval is the awaiting ledger row; nil when the item has none
	// (created before the ledger or not by the chat gate).
	Approval *ChatApproval
	// Status is pending (publish) or not_delivered.
	Status  ChatApprovalStatus
	Reason  string
	Payload map[string]any
	// NotDeliveredEvent is the audited queue event written in the same
	// transaction when Status is not_delivered.
	NotDeliveredEvent *QueueEvent
	DecidedAt         time.Time
}

// ChatApprovalStore is implemented by the PostgreSQL repository. All writes
// that change a queue decision and its delivery record are one transaction.
type ChatApprovalStore interface {
	// CreateChatGateItem inserts the queue item, its event and the awaiting
	// ledger row atomically. ErrDuplicateItem means the item already exists.
	CreateChatGateItem(ctx context.Context, item *ModerationQueueItem, event *QueueEvent, approval *ChatApproval) error
	GetChatApproval(ctx context.Context, tenantID, itemID string) (*ChatApproval, error)
	GetChatSessionState(ctx context.Context, tenantID, sessionID string) (ChatSessionState, error)
	// DecideChatApproval applies the manual approval. The queue update is
	// guarded by expectedFrom: a concurrent decision returns ErrTerminalStatus.
	DecideChatApproval(ctx context.Context, item *ModerationQueueItem, expectedFrom QueueStatus, event *QueueEvent, decision ChatApprovalDecision) error
	// ClaimChatApprovals leases pending rows to one relay at a time.
	ClaimChatApprovals(ctx context.Context, now time.Time, lease time.Duration, limit int) ([]*ChatApproval, error)
	// CompletePublishedChatApproval marks a claimed row published.
	CompletePublishedChatApproval(ctx context.Context, id string, now time.Time) error
	// CompleteNotDeliveredChatApproval marks a claimed row not_delivered and
	// writes the audited queue event in the same transaction.
	CompleteNotDeliveredChatApproval(ctx context.Context, id, reason string, event *QueueEvent, now time.Time) error
	// FailChatApproval records a publish failure; the row stays pending and is
	// retried after its lease expires.
	FailChatApproval(ctx context.Context, id, lastError string) error
}
