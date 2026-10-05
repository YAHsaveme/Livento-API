package domain

import (
	"context"

	"github.com/livento/livento/pkg/executioncontract"
)

// AIRuntimeExecutionCommandReader is the side-effect-free command audit read of
// P0-FB-021 (A2). It never claims, records or marks a replay. A missing row is
// (nil, nil); a nil Outcome on a returned record means the command is pending.
type AIRuntimeExecutionCommandReader interface {
	ReadExecutionCommand(ctx context.Context, identity executioncontract.Identity, commandID string) (*AIRuntimeExecutionCommandRecord, error)
}

// StreamStatusReader reads the stream-service business session status only: tenant-scoped, read-only and
// independent of host-config / startup eligibility (a rotated or archived config must not hide the status).
// An unknown session is ErrAIRuntimeSessionNotFound.
type StreamStatusReader interface {
	GetStreamStatus(ctx context.Context, tenantID, streamSessionID string) (string, error)
}
