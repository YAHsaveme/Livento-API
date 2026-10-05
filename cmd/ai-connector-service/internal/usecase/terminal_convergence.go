package usecase

// P0-FB-019 step 3 (default off, LIVENTO_P0_BUSINESS_CONVERGENCE_ENABLED): converge the business row
// (stream_sessions) onto a durable terminal record and only then stamp reconciled_at.
//
// The stream-service endpoint does the generation-fenced transition; this side never trusts its answer
// alone. reconciled_at is set only after the business status is READ and equals the record's outcome, so
// a lost callback, a 409 from a diverged row, or a crash between the terminal persist and the business
// update can never produce a false "reconciled". Every entry point (terminal callback replay, supervisor
// notify step, the convergence scan, the lifecycle consumer after a stop) calls Converge, which is
// idempotent on (tenant, session, generation, terminal_record_id).

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

// StreamTerminalNotification is the execution-terminal callback body.
type StreamTerminalNotification struct {
	TenantID         string                            `json:"tenant_id"`
	StreamSessionID  string                            `json:"stream_session_id"`
	Generation       string                            `json:"generation"`
	TerminalRecordID string                            `json:"terminal_record_id"`
	BusinessOutcome  executioncontract.BusinessOutcome `json:"business_outcome"`
	ReasonCode       executioncontract.ReasonCode      `json:"reason_code"`
	FailureClass     string                            `json:"failure_class,omitempty"`
	FirstAIBroadcast bool                              `json:"first_ai_broadcast"`
	TerminalAt       time.Time                         `json:"terminal_at"`
}

type StreamTerminalNotifier interface {
	ConvergeTerminal(ctx context.Context, req StreamTerminalNotification) error
}

// ConvergenceMappings reads the authoritative runtime mapping, so a record is only ever reconciled while
// its exact identity (runtime session and generation) is still the stream's current execution.
type ConvergenceMappings interface {
	GetRuntimeSession(ctx context.Context, tenantID, streamSessionID string) (*domain.AIRuntimeSession, error)
}

type ConvergenceResult string

const (
	ConvergenceSkipped  ConvergenceResult = "skipped"            // converger not configured (flag off)
	ConvergenceNoRecord ConvergenceResult = "no_record"          // nothing stored for this execution
	ConvergenceDone     ConvergenceResult = "reconciled"         // business row matches; reconciled_at set
	ConvergenceAlready  ConvergenceResult = "already_reconciled" // reconciled_at was already set
	ConvergencePending  ConvergenceResult = "pending"            // business row not terminal yet; retried by the scan
	ConvergenceStale    ConvergenceResult = "stale"              // the mapping moved on to another generation; never stamped
	ConvergenceDiverged ConvergenceResult = "diverged"           // business row is terminal with another outcome; never rewritten
)

const convergenceBusinessE = "business_store_unavailable"

type TerminalConverger struct {
	notifier StreamTerminalNotifier
	business domain.StreamStatusReader
	mappings ConvergenceMappings
	store    domain.TerminalReconciler
	clock    func() time.Time
	logger   *slog.Logger

	reconciled, diverged, pending, failed atomic.Int64
}

func NewTerminalConverger(notifier StreamTerminalNotifier, business domain.StreamStatusReader, mappings ConvergenceMappings, store domain.TerminalReconciler, logger *slog.Logger) (*TerminalConverger, error) {
	if notifier == nil || business == nil || mappings == nil || store == nil {
		return nil, errors.New("terminal convergence needs the stream notifier, the business status reader, the runtime mapping and the terminal store")
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &TerminalConverger{notifier: notifier, business: business, mappings: mappings, store: store, logger: logger,
		clock: func() time.Time { return time.Now().UTC() }}, nil
}

// ConvergenceStats are cumulative counts for operators (logged; not part of the supervisor health JSON).
type ConvergenceStats struct{ Reconciled, Diverged, Pending, Failed int64 }

func (c *TerminalConverger) Stats() ConvergenceStats {
	return ConvergenceStats{c.reconciled.Load(), c.diverged.Load(), c.pending.Load(), c.failed.Load()}
}

// Converge drives the business row to the record and stamps reconciled_at when, and only when, a fresh
// read shows the row matches. A transient failure returns an error (retry); a diverged row is a final,
// loud, counted conflict that leaves reconciled_at null.
func (c *TerminalConverger) Converge(ctx context.Context, rec domain.StoredTerminal) (ConvergenceResult, error) {
	if c == nil {
		return ConvergenceSkipped, nil
	}
	if rec.ReconciledAt != nil {
		return ConvergenceAlready, nil
	}
	id := rec.Identity
	if current, err := c.current(ctx, id); err != nil || !current {
		if err != nil {
			return ConvergencePending, err
		}
		return ConvergenceStale, nil
	}
	err := c.notifier.ConvergeTerminal(ctx, StreamTerminalNotification{
		TenantID: id.TenantID, StreamSessionID: id.BusinessSessionID, Generation: id.Generation,
		TerminalRecordID: rec.TerminalRecordID, BusinessOutcome: rec.BusinessOutcome, ReasonCode: rec.ReasonCode,
		FailureClass: failureClassOf(rec), FirstAIBroadcast: rec.FirstAIBroadcast, TerminalAt: rec.TerminalAt,
	})
	if err != nil && !errors.Is(err, ErrStreamCallbackRejected) {
		c.failed.Add(1)
		return ConvergencePending, fmt.Errorf("converge business state: %w", err)
	}
	status, readErr := c.business.GetStreamStatus(ctx, id.TenantID, id.BusinessSessionID)
	if readErr != nil {
		c.failed.Add(1)
		return ConvergencePending, fmt.Errorf("%s: %w", convergenceBusinessE, readErr)
	}
	switch status = strings.ToLower(strings.TrimSpace(status)); status {
	case strings.ToLower(string(rec.BusinessOutcome)):
		// The callback's 409 is not told apart (stale generation vs terminal row), and the status read is
		// the stream's current execution's. Re-verify the identity right before stamping.
		if current, err := c.current(ctx, id); err != nil || !current {
			if err != nil {
				return ConvergencePending, err
			}
			return ConvergenceStale, nil
		}
		if err := c.store.MarkTerminalReconciled(ctx, id.TenantID, id.BusinessSessionID, id.Generation, c.clock()); err != nil {
			if errors.Is(err, domain.ErrTerminalStaleGeneration) {
				return ConvergenceStale, nil // the mapping advanced after the last read: the store refused the stamp
			}
			c.failed.Add(1)
			return ConvergencePending, err
		}
		c.reconciled.Add(1)
		return ConvergenceDone, nil
	case "ended", "failed", "canceled":
		c.diverged.Add(1)
		c.logger.Error("terminal outcome diverges from the business row; reconciled_at stays null", "audit", "terminal_convergence", "outcome", "diverged",
			"stream_session_id", id.BusinessSessionID, "generation", id.Generation, "terminal_outcome", string(rec.BusinessOutcome), "business_status", status)
		return ConvergenceDiverged, nil
	}
	c.pending.Add(1)
	return ConvergencePending, nil
}

// current reports whether id is still the stream's current execution (runtime session and generation).
func (c *TerminalConverger) current(ctx context.Context, id executioncontract.Identity) (bool, error) {
	session, err := c.mappings.GetRuntimeSession(ctx, id.TenantID, id.BusinessSessionID)
	if err != nil {
		return false, err
	}
	live, err := executionIdentity(session)
	if err != nil {
		return false, err
	}
	return live == id, nil
}

func failureClassOf(rec domain.StoredTerminal) string {
	if rec.FailureClass == nil {
		return ""
	}
	return string(*rec.FailureClass)
}

// ConvergeIfRecorded is the post-stop and scan entry: it converges the execution's terminal record when
// one exists and is not yet reconciled. No record is not an error.
type TerminalConvergenceReader interface {
	GetTerminal(ctx context.Context, tenantID, streamSessionID, generation string) (*domain.StoredTerminal, error)
}

func (c *TerminalConverger) ConvergeIfRecorded(ctx context.Context, reader TerminalConvergenceReader, id executioncontract.Identity) (ConvergenceResult, error) {
	if c == nil {
		return ConvergenceSkipped, nil
	}
	rec, err := reader.GetTerminal(ctx, id.TenantID, id.BusinessSessionID, id.Generation)
	if errors.Is(err, domain.ErrTerminalNotFound) {
		return ConvergenceNoRecord, nil
	}
	if err != nil {
		return ConvergencePending, err
	}
	if rec.Identity != id {
		return ConvergencePending, domain.ErrTerminalBindingMismatch
	}
	return c.Converge(ctx, *rec)
}
