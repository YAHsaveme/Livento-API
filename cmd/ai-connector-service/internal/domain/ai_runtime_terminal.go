package domain

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/livento/livento/pkg/executioncontract"
)

// P0-FB-019 / C-TERMINAL-001 durable terminal outcomes (disabled slice).

var (
	ErrTerminalUnknownSession   = errors.New("terminal outcome: no runtime mapping for the business session")
	ErrTerminalStaleGeneration  = errors.New("terminal outcome: stale_generation")
	ErrTerminalBindingMismatch  = errors.New("terminal outcome: record does not match the authoritative runtime-session binding")
	ErrTerminalNotFound         = errors.New("terminal outcome not found")
	ErrTerminalOutcomesDisabled = errors.New("terminal outcomes are disabled")
)

// TerminalRejection is returned when the precedence reducer refuses a record.
// The refusal itself has already been audited durably.
type TerminalRejection struct {
	Reason   executioncontract.ReasonCode
	Audit    executioncontract.TerminalAudit
	Existing StoredTerminal
}

func (e *TerminalRejection) Error() string {
	return fmt.Sprintf("terminal outcome rejected: %s (%s)", e.Reason, e.Audit)
}

// StoredTerminal is the API's durable view: the producer record plus the
// API-owned reconciliation time. reconciled_at stays null until the gated
// business-state slice (P0-FB-019 step 3) applies it.
type StoredTerminal struct {
	executioncontract.TerminalRecord
	ReconciledAt *time.Time `json:"reconciled_at"`
	ReceivedAt   time.Time  `json:"received_at"`
}

type TerminalRecordResult struct {
	// Status is "created" or "replayed".
	Status         string         `json:"status"`
	CleanupUpdated bool           `json:"cleanup_updated"`
	Record         StoredTerminal `json:"record"`
}

// TerminalOutcomeRepository persists and reads terminal outcomes. Every call
// is scoped to one tenant through row level security.
type TerminalOutcomeRepository interface {
	RecordTerminal(ctx context.Context, record executioncontract.TerminalRecord) (TerminalRecordResult, error)
	GetTerminal(ctx context.Context, tenantID, streamSessionID, generation string) (*StoredTerminal, error)
	LatestTerminal(ctx context.Context, tenantID, streamSessionID string) (*StoredTerminal, error)
}
