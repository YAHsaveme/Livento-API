package usecase

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

// C-SESSION-PREP-001 readiness gate. Legacy-classified sessions keep their
// prior transitions. Every other session reaches READY, and live, only while
// server-owned state shows an active P0 runtime whose current generation has a
// recorded approved merchant binding. Runtime callbacks name a generation;
// they are checked against that state and never replace it.

const defaultExecutionUnreachableGrace = 2 * time.Minute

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
		runtimeFailedCheck(strings.TrimSpace(callback.Generation), now, u.options.ExecutionUnreachableGrace, u.options.SupervisorEnabled),
	)
}

// EndFromExecution moves a P0 stream to ending only when ai-connector reports
// Runtime ENDING after an applied End/Emergency End for the current
// generation (C-RESCUE-CMD-001). stop_requested lets the lifecycle consumer
// tear the Runtime down. Durable ended is P0-FB-019's.
func (u *streamUsecase) EndFromExecution(ctx context.Context, tenantID, sessionID string, callback domain.RuntimeCallback) (*domain.StreamSession, error) {
	reason := strings.TrimSpace(callback.Reason)
	if !executioncontract.ExecutionEndingReasons[executioncontract.ReasonCode(reason)] {
		return nil, fmt.Errorf("%w: unsupported execution ending reason %q", domain.ErrValidation, reason)
	}
	generation := strings.TrimSpace(callback.Generation)
	return u.readinessTransition(ctx, tenantID, sessionID, domain.StatusEnding, runtimeCallbackActor,
		reason,
		domain.EventSessionStopRequested,
		domain.StatusPatch{Metadata: map[string]any{"source": "ai-runtime-execution", "execution_ending_reason": reason}},
		func(from domain.StreamStatus, readiness domain.RuntimeReadiness) (map[string]any, error) {
			if !readiness.RescueP0() {
				return nil, fmt.Errorf("%w: stream is not a rescue-enabled P0 session", domain.ErrInvalidStatusTransition)
			}
			if generation == "" || generation != readiness.RuntimeID {
				return nil, domain.ErrStaleRuntimeGeneration
			}
			return map[string]any{"runtime_generation": generation}, requireFrom(from, domain.StatusLive, domain.StatusPaused)
		},
	)
}

// ErrBusinessPauseUnavailable: FLAG-016-1 default. AI Hold is not business
// pause, and business pause has no AI meaning for a P0 stream.
var ErrBusinessPauseUnavailable = fmt.Errorf("%w: business pause is not available for P0 sessions; use AI Hold", domain.ErrInvalidStatusTransition)

func pauseCheck(from domain.StreamStatus, readiness domain.RuntimeReadiness) (map[string]any, error) {
	if readiness.RescueP0() {
		return nil, ErrBusinessPauseUnavailable
	}
	return nil, requireFrom(from, domain.StatusLive)
}

// errLegacyEmergencyStop routes a legacy stream to the unchanged FAILED path.
var errLegacyEmergencyStop = errors.New("legacy emergency stop")

// ErrEmergencyStopUseCommand: a live rescue-enabled stream is ended only by the
// audited Runtime emergency_end command; this route would be untracked.
var ErrEmergencyStopUseCommand = fmt.Errorf("%w: use_execution_command: use the emergency_end execution command for live P0 sessions", domain.ErrInvalidStatusTransition)

// p0EmergencyStop ends a P0 stream as ending(merchant_emergency_end), never
// failed. Once live or paused the legacy route is refused (fail closed); only a
// pre-live stream, which has no speech to hard-cancel, may end here. Legacy
// streams return errLegacyEmergencyStop.
func (u *streamUsecase) p0EmergencyStop(ctx context.Context, tenantID, sessionID, actorID string, metadata map[string]any) (*domain.StreamSession, error) {
	return u.probed(ctx, tenantID, sessionID, func(probe string) (*domain.StreamSession, error) {
		return u.p0EmergencyStopProbe(ctx, tenantID, sessionID, actorID, metadata, probe)
	})
}

func (u *streamUsecase) p0EmergencyStopProbe(ctx context.Context, tenantID, sessionID, actorID string, metadata map[string]any, probe string) (*domain.StreamSession, error) {
	return u.readinessTransition(ctx, tenantID, sessionID, domain.StatusEnding, actorID,
		string(executioncontract.ReasonMerchantEmergencyEnd),
		domain.EventSessionStopRequested,
		domain.StatusPatch{Metadata: metadata},
		func(from domain.StreamStatus, readiness domain.RuntimeReadiness) (map[string]any, error) {
			// A dead execution has no Runtime to hard-cancel: legacy emergency stop.
			if !readiness.RescueP0() {
				return nil, errLegacyEmergencyStop
			}
			if from == domain.StatusLive || from == domain.StatusPaused {
				dead, needProbe := readiness.ExecutionLiveness(u.clock.Now(), u.options.ExecutionUnreachableGrace, probe)
				if needProbe {
					return nil, errExecutionProbeRequired
				}
				if !dead {
					return nil, ErrEmergencyStopUseCommand
				}
				return nil, errLegacyEmergencyStop // dead: nothing to hard-cancel
			}
			return nil, requireFrom(from, domain.StatusPreparing, domain.StatusReady)
		},
	)
}

// ErrBusinessEndUseCommand: owner/admin /stop, /complete and /fail would end a
// live rescue-enabled stream with no audited command. Only the HTTP entry points
// call these use-cases; system paths (scheduler RequestOverdueStops, Runtime
// evidence EndFromExecution, lifecycle/entitlement consumers) do not.
var ErrBusinessEndUseCommand = fmt.Errorf("%w: use_execution_command: use the end or emergency_end execution command for live P0 sessions", domain.ErrInvalidStatusTransition)

func (u *streamUsecase) businessEndCheck(probe string, allowed ...domain.StreamStatus) domain.ReadinessCheck {
	return func(from domain.StreamStatus, readiness domain.RuntimeReadiness) (map[string]any, error) {
		if readiness.RescueP0() && (from == domain.StatusLive || from == domain.StatusPaused) {
			dead, needProbe := readiness.ExecutionLiveness(u.clock.Now(), u.options.ExecutionUnreachableGrace, probe)
			if needProbe {
				return nil, errExecutionProbeRequired
			}
			if !dead {
				return nil, ErrBusinessEndUseCommand
			}
		}
		return nil, requireFrom(from, allowed...)
	}
}

// errExecutionProbeRequired asks the caller to run the end-time probe and retry;
// it never leaves the usecase.
var errExecutionProbeRequired = errors.New("execution probe required")

// probed runs an owner end transition and, only when stored unreachable evidence
// is stale, probes the Runtime through ai-connector (detached context, own
// timeout, so the owner request can neither fake nor suppress the answer) and
// retries once with the result. A missing prober or failed probe fails closed.
func (u *streamUsecase) probed(ctx context.Context, tenantID, sessionID string, run func(probe string) (*domain.StreamSession, error)) (*domain.StreamSession, error) {
	session, err := run("")
	if !errors.Is(err, errExecutionProbeRequired) {
		return session, err
	}
	state := "unknown"
	if prober := u.options.ExecutionProber; prober != nil {
		probeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), u.options.ExecutionProbeTimeout)
		got, probeErr := prober.ProbeExecution(probeCtx, tenantID, sessionID)
		cancel()
		if probeErr == nil && got != "" {
			state = got
		}
	}
	return run(state)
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
		if readiness.Platform == domain.PlatformFacebook {
			if err := readiness.FacebookBindingError(); err != nil {
				return nil, err
			}
		}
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
//
// Facebook: a client-supplied Live id is always refused (403). Without the
// P0-FB-010 media gate (mediaGated false, P0_MEDIA_JOIN_ENABLED off) or for a
// non-P0 Facebook session no media evidence can exist, so GoLive stays closed
// with MEDIA_CAPABILITY_REQUIRED. With the gate on, a Facebook P0 session goes
// live only on a verified 012 binding AND the API-recorded media readiness for
// the current generation (requireMediaReadiness); READY or a binding alone is
// never proof of broadcast.
func goLiveCheck(requestedExternalID string, mediaGated bool) domain.ReadinessCheck {
	return func(from domain.StreamStatus, readiness domain.RuntimeReadiness) (map[string]any, error) {
		if readiness.Platform == domain.PlatformFacebook {
			if requestedExternalID != "" {
				return nil, domain.ErrPlatformBindingDenied
			}
			if !mediaGated || !readiness.FacebookP0() {
				return nil, domain.ErrMediaCapabilityRequired
			}
			if err := readiness.FacebookBindingError(); err != nil {
				return nil, err
			}
			return requireMediaReadiness(goLiveRuntimeCheck)(from, readiness)
		}
		return goLiveRuntimeCheck(from, readiness)
	}
}

func goLiveRuntimeCheck(from domain.StreamStatus, readiness domain.RuntimeReadiness) (map[string]any, error) {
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

func facebookStartCheck(from domain.StreamStatus, readiness domain.RuntimeReadiness) (map[string]any, error) {
	if err := requireFrom(from, domain.StatusDraft, domain.StatusScheduled); err != nil {
		return nil, err
	}
	return nil, readiness.FacebookBindingError()
}

// runtimeFailedCheck lets a runtime failure report fail a P0 stream only for
// the current generation. A report without a generation cannot fail a stream
// whose runtime is active: it predates that runtime (e.g. a lost start race).
// Runtime failure reports come only from preparation, so for P0 they can fail
// only a stream that is still preparing; a late or redelivered prepare event
// cannot fail a READY, live or ending session.
func runtimeFailedCheck(generation string, now time.Time, grace time.Duration, readyDeadFails bool) domain.ReadinessCheck {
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
		// System-originated: a marked live stream whose execution is dead by
		// server evidence is failed through this normal path.
		if readiness.RescueP0() && generation != "" {
			if dead, _ := readiness.ExecutionLiveness(now, grace, ""); dead {
				if readyDeadFails {
					return nil, requireFrom(from, domain.StatusPreparing, domain.StatusReady, domain.StatusLive, domain.StatusPaused)
				}
				return nil, requireFrom(from, domain.StatusPreparing, domain.StatusLive, domain.StatusPaused)
			}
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
