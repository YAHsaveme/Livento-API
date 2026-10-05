package usecase

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

// P0-FB-019 step 3 (default off): a P0 stream's business row converges onto its durable terminal
// record. normal_end / merchant_emergency_end / entitlement_exhausted -> ENDED, pre_live_cancel ->
// CANCELED (never after the stream went live), execution_failed -> FAILED. The row is locked with the
// runtime binding, the generation and the derived terminal record id are fenced, and a row that is
// already terminal never changes: a repeat that matches is an idempotent success, a different terminal
// (late success after FAILED, late failure after ENDED) is a conflict and nothing is rewritten.
// Legacy streams are never touched.

func (u *streamUsecase) ConvergeTerminal(ctx context.Context, tenantID, sessionID string, req domain.TerminalConvergence) (*domain.StreamSession, error) {
	if !u.options.BusinessConvergenceEnabled {
		return nil, domain.ErrBusinessConvergenceDisabled
	}
	generation := strings.TrimSpace(req.Generation)
	to, reason, err := convergenceTarget(req)
	if err != nil {
		return nil, err
	}
	patch := domain.StatusPatch{ActualEndAt: &req.TerminalAt, Metadata: map[string]any{
		"source": "p0-terminal-convergence", "terminal_record_id": req.TerminalRecordID,
		"terminal_generation": generation, "termination_reason": req.ReasonCode,
	}}
	switch to {
	case domain.StatusFailed:
		patch.FailureReason = req.ReasonCode + ":" + req.FailureClass
		patch.Metadata["failure_class"] = req.FailureClass
	case domain.StatusCanceled:
		patch.ActualEndAt, patch.CancellationReason = nil, req.ReasonCode
	}
	event := map[domain.StreamStatus]string{domain.StatusEnded: domain.EventSessionEnded,
		domain.StatusCanceled: domain.EventSessionCanceled, domain.StatusFailed: domain.EventSessionFailed}[to]
	check := func(from domain.StreamStatus, readiness domain.RuntimeReadiness) (map[string]any, error) {
		if readiness.Legacy() || readiness.RuntimeID == "" {
			return nil, fmt.Errorf("%w: not a P0 execution", domain.ErrInvalidStatusTransition)
		}
		if generation != readiness.RuntimeID {
			return nil, domain.ErrStaleRuntimeGeneration
		}
		id := executioncontract.Identity{TenantID: tenantID, BusinessSessionID: sessionID, RuntimeSessionID: readiness.RuntimeSessionID, Generation: generation}
		if req.TerminalRecordID != executioncontract.TerminalRecordID(id) {
			return nil, domain.ErrStaleRuntimeGeneration
		}
		if from == to {
			return nil, domain.ErrTerminalAlreadyConverged
		}
		switch to {
		case domain.StatusEnded:
			return nil, requireFrom(from, domain.StatusEnding, domain.StatusLive, domain.StatusPaused)
		case domain.StatusCanceled:
			if readiness.ActualStartAt != nil || req.FirstAIBroadcast {
				return nil, fmt.Errorf("%w: pre-live cancel after the stream went live", domain.ErrInvalidStatusTransition)
			}
			return nil, requireFrom(from, domain.StatusPreparing, domain.StatusReady, domain.StatusEnding)
		}
		return nil, requireFrom(from, domain.StatusPreparing, domain.StatusReady, domain.StatusLive, domain.StatusPaused, domain.StatusEnding)
	}
	session, err := u.readinessTransition(ctx, tenantID, sessionID, to, runtimeCallbackActor, reason, event, patch, check)
	if !errors.Is(err, domain.ErrTerminalAlreadyConverged) {
		return session, err
	}
	// The row is already at the target status, but possibly from an independent path (the runtime-failed
	// callback, CompleteSession) that knew nothing of this record. Replay only when this record's
	// evidence is already recorded; otherwise apply its details (failure class, durable terminal time,
	// record identity) idempotently, without a second lifecycle event.
	applier, ok := u.repo.(domain.TerminalEvidenceApplier)
	if !ok {
		return nil, fmt.Errorf("terminal evidence cannot be recorded by this repository")
	}
	patch.ActorID, patch.Reason, patch.OccurredAt = runtimeCallbackActor, reason, u.clock.Now()
	session, _, err = applier.ApplyTerminalEvidence(ctx, tenantID, sessionID, to, patch, check)
	return session, err
}

// convergenceTarget validates the C-TERMINAL-001 reason/outcome matrix and returns the business status
// and the termination reason.
func convergenceTarget(req domain.TerminalConvergence) (domain.StreamStatus, string, error) {
	bad := func() (domain.StreamStatus, string, error) {
		return "", "", fmt.Errorf("%w: terminal outcome %s does not match reason %s", domain.ErrValidation, req.Outcome, req.ReasonCode)
	}
	if strings.TrimSpace(req.Generation) == "" || req.TerminalRecordID == "" || req.TerminalAt.IsZero() {
		return "", "", fmt.Errorf("%w: generation, terminal_record_id and terminal_at are required", domain.ErrValidation)
	}
	reason := executioncontract.ReasonCode(req.ReasonCode)
	switch executioncontract.BusinessOutcome(req.Outcome) {
	case executioncontract.OutcomeEnded:
		if reason == executioncontract.ReasonNormalEnd || reason == executioncontract.ReasonMerchantEmergencyEnd || reason == executioncontract.ReasonEntitlementExhausted {
			return domain.StatusEnded, req.ReasonCode, nil
		}
	case executioncontract.OutcomeCanceled:
		if reason == executioncontract.ReasonPreLiveCancel && !req.FirstAIBroadcast {
			return domain.StatusCanceled, req.ReasonCode, nil
		}
	case executioncontract.OutcomeFailed:
		if reason == executioncontract.ReasonExecutionFailed && req.FailureClass != "" {
			return domain.StatusFailed, req.ReasonCode, nil
		}
	}
	return bad()
}
