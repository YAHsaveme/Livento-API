package domain

import (
	"context"
	"errors"

	"github.com/livento/livento/pkg/executioncontract"
)

var (
	// ErrExecutionCommandConflict: a command_id was reused with another intent.
	ErrExecutionCommandConflict = errors.New("duplicate_command_conflict: command_id was already used with another intent")
	// ErrUseExecutionCommand: a legacy control route was used on a P0 session.
	ErrUseExecutionCommand = errors.New("use_execution_command: P0 sessions accept only authorized execution commands")
	// ErrDirectInputDisabled: a direct viewer-shaped input or free-speech route
	// (events, chat, ingest, say, attach, plan/create, live-avatar speak/chat)
	// was used on a P0 session. P0-FB-015: only the moderated approved topic may
	// deliver viewer input, and merchant free speech is disabled.
	ErrDirectInputDisabled = errors.New("direct_input_disabled: P0 sessions accept viewer input only through the moderated approved path")
)

// AIRuntimeExecutionCommandRecord is the durable C-RESCUE-CMD-001 record of
// one command. Outcome is nil while the Runtime result is still unknown.
type AIRuntimeExecutionCommandRecord struct {
	Request         executioncontract.CommandRequest
	Outcome         *executioncontract.CommandOutcome
	RuntimeReplayed bool
	ReplayCount     int
}

// SameIntent reports whether req is the request originally bound to the ID.
func (r *AIRuntimeExecutionCommandRecord) SameIntent(req executioncontract.CommandRequest) bool {
	return r.Request.Identity == req.Identity && r.Request.CommandID == req.CommandID &&
		r.Request.Command == req.Command && r.Request.ActorID == req.ActorID &&
		r.Request.RequestedAt.Equal(req.RequestedAt)
}

type AIRuntimeExecutionCommandRepository interface {
	// ClaimExecutionCommand inserts a pending record or returns the existing
	// one for (tenant, business session, generation, command_id).
	ClaimExecutionCommand(ctx context.Context, req executioncontract.CommandRequest) (*AIRuntimeExecutionCommandRecord, error)
	// RecordExecutionCommandOutcome fills only a pending record; a recorded
	// outcome is never overwritten and is returned instead.
	RecordExecutionCommandOutcome(ctx context.Context, outcome executioncontract.CommandOutcome, runtimeReplayed bool) (*AIRuntimeExecutionCommandRecord, error)
	MarkExecutionCommandReplayed(ctx context.Context, identity executioncontract.Identity, commandID string) error
	// FindAppliedTerminalCommand returns the latest applied end/emergency_end
	// for the generation, or nil.
	FindAppliedTerminalCommand(ctx context.Context, identity executioncontract.Identity) (*AIRuntimeExecutionCommandRecord, error)
}
