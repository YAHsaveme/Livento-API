package domain

import (
	"context"
	"time"
)

// P0-FB-020 repository surface used only by the failure supervisor. Both are additive and
// need no migration.

// RuntimeSessionSupervision is implemented by the Postgres runtime-session repository.
type RuntimeSessionSupervision interface {
	// MarkRuntimeSessionLost retires a runtime row whose Runtime cannot be stopped because it
	// cannot be reached: active or stopping becomes failed with last_error set. It is a
	// compare-and-swap on the execution generation, so a newer generation is never touched.
	// It reports whether a row changed; a repeat is (false, nil).
	MarkRuntimeSessionLost(ctx context.Context, tenantID, streamSessionID, generation, lastError string, at time.Time) (bool, error)
	// ListStaleStartingRuntimeSessionsAfter pages rows still starting that have not moved since
	// olderThan (a crash during start), keyset by id.
	ListStaleStartingRuntimeSessionsAfter(ctx context.Context, olderThan time.Time, afterID string, limit int) ([]*AIRuntimeSession, error)
	// ListStaleStoppingRuntimeSessionsAfter pages rows left stopping by a crash inside Stop.
	ListStaleStoppingRuntimeSessionsAfter(ctx context.Context, olderThan time.Time, afterID string, limit int) ([]*AIRuntimeSession, error)
}

// TerminalReconciler records, once, that the business stream state was reconciled with a
// terminal record (reconciled_at). A repeat changes nothing.
type TerminalReconciler interface {
	MarkTerminalReconciled(ctx context.Context, tenantID, streamSessionID, generation string, at time.Time) error
}
