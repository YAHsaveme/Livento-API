package usecase

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

// C-SESSION-PREP-001 readiness gate. Legacy-classified sessions keep their
// prior transitions. Every other session reaches READY, and live, only while
// server-owned state shows an active P0 runtime whose current generation has a
// recorded approved merchant binding. Runtime callbacks name a generation;
// they are checked against that state and never replace it.

const readinessEvidenceSource = "server_verified_merchant_binding"

func (u *streamUsecase) ConfirmRuntimeReady(ctx context.Context, tenantID, sessionID string, callback domain.RuntimeCallback) (*domain.StreamSession, error) {
	return u.readinessTransition(ctx, tenantID, sessionID, domain.StatusReady, runtimeCallbackActor,
		defaultReason(callback.Reason, "ai_runtime_ready"),
		domain.EventSessionReady,
		domain.StatusPatch{Metadata: map[string]any{
			"ai_runtime_session_id":  strings.TrimSpace(callback.AISessionID),
			"ai_runtime_livekit_url": strings.TrimSpace(callback.LiveKitURL),
		}},
		u.mediaReadyCheck(readyCheck(callback)),
	)
}

func (u *streamUsecase) FailFromRuntime(ctx context.Context, tenantID, sessionID string, callback domain.RuntimeCallback) (*domain.StreamSession, error) {
	reason := defaultReason(callback.Reason, "ai_runtime_start_failed")
	now := u.clock.Now()
	return u.readinessTransition(ctx, tenantID, sessionID, domain.StatusFailed, runtimeCallbackActor,
		reason,
		domain.EventSessionFailed,
		domain.StatusPatch{FailureReason: reason, ActualEndAt: &now, Metadata: map[string]any{"source": "ai-runtime"}},
		runtimeFailedCheck(strings.TrimSpace(callback.Generation)),
	)
}

const runtimeCallbackActor = "ai-connector-service"

func (u *streamUsecase) readinessTransition(ctx context.Context, tenantID, sessionID string, to domain.StreamStatus, actorID, reason, eventType string, patch domain.StatusPatch, check domain.ReadinessCheck) (*domain.StreamSession, error) {
	patch.ActorID = strings.TrimSpace(actorID)
	patch.Reason = strings.TrimSpace(reason)
	patch.OccurredAt = u.clock.Now()
	session, err := u.repo.TransitionWithRuntimeReadiness(ctx, tenantID, sessionID, to, patch, check)
	if err != nil {
		return nil, err
	}
	u.publish(ctx, eventType, session, actorID, reason, patch.Metadata)
	if egressCleanupStatus(to) {
		u.afterTerminalCommit(ctx, tenantID, sessionID, false, false)
	}
	return session, nil
}

// readyCheck admits preparing -> READY. A callback's generation and Runtime
// session must be the current ones; stale ones are rejected even when the
// stream is already READY so a replay cannot be mistaken for confirmation.
func readyCheck(callback domain.RuntimeCallback) domain.ReadinessCheck {
	return func(from domain.StreamStatus, readiness domain.RuntimeReadiness) (map[string]any, error) {
		if readiness.Legacy() {
			return nil, requireFrom(from, domain.StatusPreparing)
		}
		if generation := strings.TrimSpace(callback.Generation); generation != "" && generation != readiness.RuntimeID {
			return nil, domain.ErrStaleRuntimeGeneration
		}
		if runtimeID := strings.TrimSpace(callback.AISessionID); runtimeID != "" && runtimeID != readiness.RuntimeSessionID {
			return nil, domain.ErrStaleRuntimeGeneration
		}
		generation, ok := readiness.BoundGeneration()
		if !ok {
			return nil, domain.ErrReadinessEvidenceRequired
		}
		if err := requireFrom(from, domain.StatusPreparing); err != nil {
			return nil, err
		}
		return map[string]any{"runtime_generation": generation, "readiness_evidence": readinessEvidenceSource}, nil
	}
}

// mediaReadyCheck adds the P0-FB-010 media requirement. With the media join
// disabled (MediaGate nil) it is the identity, so READY behaves as before.
// For Facebook P0 the API-produced media readiness for the current generation
// must be recorded (D6); Owner/Admin MarkReady cannot bypass it.
func (u *streamUsecase) mediaReadyCheck(inner domain.ReadinessCheck) domain.ReadinessCheck {
	if u.options.MediaGate == nil {
		return inner
	}
	return requireMediaReadiness(inner)
}

func requireMediaReadiness(inner domain.ReadinessCheck) domain.ReadinessCheck {
	return func(from domain.StreamStatus, readiness domain.RuntimeReadiness) (map[string]any, error) {
		evidence, err := inner(from, readiness)
		if err != nil || !readiness.FacebookP0() {
			return evidence, err
		}
		if _, ok := readiness.MediaReadyGeneration(); !ok {
			return nil, domain.ErrMediaReadinessRequired
		}
		evidence["media_readiness_evidence"] = mediaEvidenceSource
		return evidence, nil
	}
}

const mediaEvidenceSource = "server_verified_media_join"

// goLiveCheck closes the P0 preparing -> live shortcut and re-verifies the
// evidence, so a runtime stopped after READY cannot be taken live.
func goLiveCheck(from domain.StreamStatus, readiness domain.RuntimeReadiness) (map[string]any, error) {
	if readiness.Legacy() {
		return nil, requireFrom(from, domain.StatusPreparing, domain.StatusReady)
	}
	if err := requireFrom(from, domain.StatusReady); err != nil {
		return nil, err
	}
	generation, ok := readiness.BoundGeneration()
	if !ok {
		return nil, domain.ErrReadinessEvidenceRequired
	}
	return map[string]any{"runtime_generation": generation, "readiness_evidence": readinessEvidenceSource}, nil
}

// runtimeFailedCheck lets a runtime failure report fail a P0 stream only for
// the current generation. A report without a generation cannot fail a stream
// whose runtime is active: it predates that runtime (e.g. a lost start race).
// Runtime failure reports come only from preparation, so for P0 they can fail
// only a stream that is still preparing; a late or redelivered prepare event
// cannot fail a READY, live or ending session.
func runtimeFailedCheck(generation string) domain.ReadinessCheck {
	return func(from domain.StreamStatus, readiness domain.RuntimeReadiness) (map[string]any, error) {
		if readiness.Legacy() {
			return nil, requireFrom(from, domain.StatusPreparing, domain.StatusReady, domain.StatusLive, domain.StatusPaused, domain.StatusEnding)
		}
		if generation != "" && generation != readiness.RuntimeID {
			return nil, domain.ErrStaleRuntimeGeneration
		}
		if generation == "" && readiness.RuntimeStatus == "active" {
			return nil, domain.ErrStaleRuntimeGeneration
		}
		return nil, requireFrom(from, domain.StatusPreparing)
	}
}

func requireFrom(from domain.StreamStatus, allowed ...domain.StreamStatus) error {
	if !slices.Contains(allowed, from) {
		return fmt.Errorf("%w: %s", domain.ErrInvalidStatusTransition, from)
	}
	return nil
}
