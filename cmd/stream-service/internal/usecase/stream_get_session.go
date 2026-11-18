package usecase

import (
	"context"
	"errors"
	"fmt"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"strings"
)

func (u *streamUsecase) GetSession(ctx context.Context, tenantID, sessionID string) (*domain.StreamSession, error) {
	return u.repo.GetSession(ctx, tenantID, sessionID)
}

func (u *streamUsecase) ListSessions(ctx context.Context, filter domain.ListSessionsFilter) ([]*domain.StreamSession, error) {
	if filter.Limit <= 0 {
		filter.Limit = u.options.DefaultListPageLimit
	}
	if filter.Limit > maxListLimit {
		filter.Limit = maxListLimit
	}
	if filter.Offset < 0 {
		filter.Offset = 0
	}
	if filter.Status != "" && !filter.Status.Valid() {
		return nil, fmt.Errorf("%w: %s", domain.ErrInvalidStatus, filter.Status)
	}
	return u.repo.ListSessions(ctx, filter)
}

func (u *streamUsecase) UpdateSession(ctx context.Context, tenantID, sessionID, actorID string, req domain.UpdateSessionRequest) (*domain.StreamSession, error) {
	session, err := u.repo.GetSession(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	if session.Status != domain.StatusDraft && session.Status != domain.StatusScheduled {
		return u.updateStudioLayoutOnly(ctx, session, actorID, req)
	}

	startChanged := false
	if req.AIHostConfigID != nil {
		session.AIHostConfigID = strings.TrimSpace(*req.AIHostConfigID)
	}
	if req.Title != nil {
		session.Title = strings.TrimSpace(*req.Title)
	}
	if req.Description != nil {
		session.Description = strings.TrimSpace(*req.Description)
	}
	if req.PlatformAccountID != nil {
		if session.Platform == domain.PlatformFacebook && strings.TrimSpace(*req.PlatformAccountID) != session.PlatformAccountID {
			return nil, fmt.Errorf("%w: Facebook Page is immutable after verified provisioning", domain.ErrPlatformBindingDenied)
		}
		session.PlatformAccountID = strings.TrimSpace(*req.PlatformAccountID)
	}
	if req.AutoStart != nil {
		session.AutoStart = *req.AutoStart
	}
	if req.Priority != nil {
		session.Priority = *req.Priority
	}
	if req.ScheduledStartAt != nil {
		session.ScheduledStartAt = req.ScheduledStartAt.UTC()
		startChanged = true
	}
	if req.ScheduledEndAt != nil {
		session.ScheduledEndAt = normalizeTimePtr(req.ScheduledEndAt)
	}
	if req.Metadata != nil {
		session.Metadata = cloneMetadata(req.Metadata)
	}
	if session.Platform == domain.PlatformFacebook {
		// Binding and readiness metadata stay server-owned across every edit.
		session.Metadata = canonicalSessionMetadata(session.Platform, session.Metadata, session.PlatformConnectionID, session.PlatformAccountID)
	}

	session.UpdatedBy = strings.TrimSpace(actorID)
	session.UpdatedAt = u.clock.Now()

	if err := u.validateSession(session, session.UpdatedAt, !startChanged); err != nil {
		return nil, err
	}
	if err := u.repo.UpdateSession(ctx, session); err != nil {
		return nil, err
	}
	return session, nil
}

// updateStudioLayoutOnly is the edit left once a session is past scheduled and until it ends (preparing, ready, live,
// paused): only metadata.studio_layout may change, merged into the stored metadata so runtime keys survive. The egress
// layout page re-reads the manifest, so the change reaches a running broadcast without restarting it.
func (u *streamUsecase) updateStudioLayoutOnly(ctx context.Context, session *domain.StreamSession, actorID string, req domain.UpdateSessionRequest) (*domain.StreamSession, error) {
	if !domain.SessionAllowsAssetChanges(session.Status) {
		return nil, fmt.Errorf("%w: only draft and scheduled sessions can be edited", domain.ErrInvalidStatusTransition)
	}
	if req.AIHostConfigID != nil || req.Title != nil || req.Description != nil || req.PlatformAccountID != nil ||
		req.AutoStart != nil || req.Priority != nil || req.ScheduledStartAt != nil || req.ScheduledEndAt != nil {
		return nil, fmt.Errorf("%w: once a session is past scheduled only studio_layout can be edited", domain.ErrInvalidStatusTransition)
	}
	raw, ok := req.Metadata[studioLayoutMetadataKey]
	if !ok {
		return session, nil
	}
	if err := validateStudioLayoutMetadata(map[string]any{studioLayoutMetadataKey: raw}); err != nil {
		return nil, err
	}
	if layout, _ := decodeStudioLayout(raw, true); layout.Avatar == nil && layout.OrderTag == nil { // validated above
		raw = nil // null or {} clears the owner's placement
	}
	return u.repo.PatchSessionStudioLayout(ctx, session.TenantID, session.ID, strings.TrimSpace(actorID), raw, u.clock.Now())
}

func (u *streamUsecase) ScheduleSession(ctx context.Context, tenantID, sessionID, actorID string, req domain.ScheduleSessionRequest) (*domain.StreamSession, error) {
	session, err := u.repo.GetSession(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	if session.Status != domain.StatusDraft && session.Status != domain.StatusScheduled {
		return nil, fmt.Errorf("%w: only draft and scheduled sessions can be scheduled", domain.ErrInvalidStatusTransition)
	}

	session.ScheduledStartAt = req.ScheduledStartAt.UTC()
	session.ScheduledEndAt = normalizeTimePtr(req.ScheduledEndAt)
	if req.AutoStart != nil {
		session.AutoStart = *req.AutoStart
	}
	if req.Priority != nil {
		session.Priority = *req.Priority
	}
	session.UpdatedBy = strings.TrimSpace(actorID)
	session.UpdatedAt = u.clock.Now()

	if err := u.validateSession(session, session.UpdatedAt, false); err != nil {
		return nil, err
	}
	if err := u.repo.UpdateSession(ctx, session); err != nil {
		return nil, err
	}

	if session.Status == domain.StatusDraft {
		session, err = u.transition(ctx, tenantID, sessionID, []domain.StreamStatus{domain.StatusDraft}, domain.StatusScheduled, actorID, req.Reason, domain.EventSessionScheduled, domain.StatusPatch{})
		if err != nil {
			return nil, err
		}
	} else {
		u.publish(ctx, domain.EventSessionScheduled, session, actorID, req.Reason, nil)
	}
	return session, nil
}

func (u *streamUsecase) StartSession(ctx context.Context, tenantID, sessionID, actorID string, req domain.TransitionRequest) (*domain.StreamSession, error) {
	session, err := u.repo.GetSession(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	if err := u.validateRunnable(session); err != nil {
		return nil, err
	}
	if session.Platform == domain.PlatformFacebook {
		return u.readinessTransition(ctx, tenantID, sessionID, domain.StatusPreparing, actorID,
			defaultReason(req.Reason, "start_requested"), domain.EventSessionPrepareRequested,
			domain.StatusPatch{Metadata: cloneMetadata(req.Metadata)}, facebookStartCheck)
	}
	return u.transition(ctx, tenantID, sessionID,
		[]domain.StreamStatus{domain.StatusDraft, domain.StatusScheduled},
		domain.StatusPreparing,
		actorID,
		defaultReason(req.Reason, "start_requested"),
		domain.EventSessionPrepareRequested,
		domain.StatusPatch{Metadata: cloneMetadata(req.Metadata)},
	)
}

// MarkReady is gated by server-owned readiness evidence; an Owner/Admin
// request cannot force a P0 session READY (see stream_runtime_readiness.go).
func (u *streamUsecase) MarkReady(ctx context.Context, tenantID, sessionID, actorID string, req domain.TransitionRequest) (*domain.StreamSession, error) {
	return u.readinessTransition(ctx, tenantID, sessionID, domain.StatusReady, actorID,
		defaultReason(req.Reason, "runtime_ready"),
		domain.EventSessionReady,
		domain.StatusPatch{Metadata: cloneMetadata(req.Metadata)},
		u.mediaReadyCheck(readyCheck(domain.RuntimeCallback{})),
	)
}

func (u *streamUsecase) GoLive(ctx context.Context, tenantID, sessionID, actorID string, req domain.TransitionRequest) (*domain.StreamSession, error) {
	if u.options.MediaGate == nil {
		return u.goLive(ctx, tenantID, sessionID, actorID, req)
	}
	// Facebook P0 GoLive publishes a Live and can clean it up, so concurrent calls
	// for one session run one at a time; the loser sees LIVE and returns it (F2).
	var session *domain.StreamSession
	run := func() (err error) {
		session, err = u.goLive(ctx, tenantID, sessionID, actorID, req)
		return err
	}
	var err error
	if locker, ok := u.repo.(domain.GoLiveLocker); ok {
		err = locker.WithGoLiveLock(ctx, tenantID, sessionID, run)
	} else {
		// Process-local, refcounted per-session mutex for repos without a DB lock (dev/tests).
		defer u.goLiveMu.lock(tenantID + ":" + sessionID)()
		err = run()
	}
	return session, err
}

func (u *streamUsecase) goLive(ctx context.Context, tenantID, sessionID, actorID string, req domain.TransitionRequest) (*domain.StreamSession, error) {
	now := u.clock.Now()
	externalSessionID := strings.TrimSpace(req.ExternalSessionID)
	gated, already, err := u.prepareMediaGoLive(ctx, tenantID, sessionID, externalSessionID)
	if err != nil || already != nil {
		return already, err
	}
	if gated {
		// The Live id is server-owned (009 binding); prepareMediaGoLive rejected a client value.
		externalSessionID = ""
	}
	session, err := u.readinessTransition(ctx, tenantID, sessionID, domain.StatusLive, actorID,
		defaultReason(req.Reason, "live_started"),
		domain.EventSessionStarted,
		domain.StatusPatch{
			ExternalSessionID: externalSessionID,
			ActualStartAt:     &now,
			Metadata:          cloneMetadata(req.Metadata),
		},
		goLiveCheck(strings.TrimSpace(req.ExternalSessionID), gated),
	)
	if err != nil && gated {
		// Publish succeeded but ready -> live did not. Decide from a fresh read, never from
		// the error alone: a duplicate call, a cancelled context or a post-commit error must
		// not tear down a LIVE session.
		fresh := context.WithoutCancel(ctx)
		current, getErr := u.repo.GetSession(fresh, tenantID, sessionID)
		if getErr != nil {
			return nil, err // unknown state: no cleanup; the media worker's terminal cleanup remains
		}
		if current.Status == domain.StatusLive {
			return current, nil
		}
		// Not LIVE: stop egress, end the Live, audit.
		u.options.MediaGate.FaultCleanup(fresh, tenantID, sessionID, "golive_transition_failed")
		u.publish(fresh, eventMediaFaultCleanup, current, actorID, "golive_transition_failed", nil)
	}
	return session, err
}

const eventMediaFaultCleanup = "stream.session.media_fault_cleanup"

// prepareMediaGoLive runs the fresh media re-check and the server-side
// publish for Facebook P0 sessions when the media join is enabled. The session
// must already be READY, so an illegal GoLive never publishes a Live.
func (u *streamUsecase) prepareMediaGoLive(ctx context.Context, tenantID, sessionID, requestedExternalID string) (gated bool, live *domain.StreamSession, err error) {
	gate := u.options.MediaGate
	if gate == nil {
		return false, nil, nil
	}
	applies, err := gate.Applies(ctx, tenantID, sessionID)
	if err != nil || !applies {
		return false, nil, err
	}
	if requestedExternalID != "" {
		// Same 403 as goLiveCheck, raised BEFORE anything is published: a client
		// Live id is never accepted for Facebook P0 (012 binding gate).
		return false, nil, domain.ErrPlatformBindingDenied
	}
	current, err := u.repo.GetSession(ctx, tenantID, sessionID)
	if err != nil {
		return false, nil, err
	}
	if current.Status == domain.StatusLive {
		return true, current, nil // duplicate GoLive: idempotent, no publish, no event
	}
	if err := requireFrom(current.Status, domain.StatusReady); err != nil {
		return false, nil, err
	}
	// Credit before publish: a duplicate call on a LIVE session returned above, so a running Live is never
	// interrupted by a balance that has since dropped.
	if cg := u.options.CreditGate; cg != nil {
		if err := cg.CanGoLive(ctx, tenantID); err != nil {
			return false, nil, err
		}
	}
	if err := gate.PrepareGoLive(ctx, tenantID, sessionID); err != nil {
		return false, nil, err
	}
	return true, nil, nil
}

func (u *streamUsecase) PauseSession(ctx context.Context, tenantID, sessionID, actorID string, req domain.TransitionRequest) (*domain.StreamSession, error) {
	// P0-FB-016 / FLAG-016-1: P0 streams reject business pause; legacy unchanged.
	return u.readinessTransition(ctx, tenantID, sessionID,
		domain.StatusPaused,
		actorID,
		defaultReason(req.Reason, "paused_by_operator"),
		domain.EventSessionPaused,
		domain.StatusPatch{Metadata: cloneMetadata(req.Metadata)},
		pauseCheck,
	)
}

func (u *streamUsecase) ResumeSession(ctx context.Context, tenantID, sessionID, actorID string, req domain.TransitionRequest) (*domain.StreamSession, error) {
	return u.transition(ctx, tenantID, sessionID,
		[]domain.StreamStatus{domain.StatusPaused},
		domain.StatusLive,
		actorID,
		defaultReason(req.Reason, "resumed_by_operator"),
		domain.EventSessionResumed,
		domain.StatusPatch{Metadata: cloneMetadata(req.Metadata)},
	)
}

func (u *streamUsecase) RequestStopSession(ctx context.Context, tenantID, sessionID, actorID string, req domain.TransitionRequest) (*domain.StreamSession, error) {
	reason := defaultReason(req.Reason, "stop_requested")
	return u.probed(ctx, tenantID, sessionID, func(probe string) (*domain.StreamSession, error) {
		return u.readinessTransition(ctx, tenantID, sessionID, domain.StatusEnding, actorID, reason,
			domain.EventSessionStopRequested,
			domain.StatusPatch{Metadata: cloneMetadata(req.Metadata)},
			u.businessEndCheck(probe, domain.StatusPreparing, domain.StatusReady, domain.StatusLive, domain.StatusPaused),
		)
	})
}

func (u *streamUsecase) CompleteSession(ctx context.Context, tenantID, sessionID, actorID string, req domain.TransitionRequest) (*domain.StreamSession, error) {
	now := u.clock.Now()
	reason := defaultReason(req.Reason, "ended")
	return u.probed(ctx, tenantID, sessionID, func(probe string) (*domain.StreamSession, error) {
		return u.readinessTransition(ctx, tenantID, sessionID, domain.StatusEnded, actorID, reason,
			domain.EventSessionEnded,
			domain.StatusPatch{ActualEndAt: &now, Metadata: cloneMetadata(req.Metadata)},
			u.businessEndCheck(probe, domain.StatusEnding, domain.StatusLive, domain.StatusPaused),
		)
	})
}

func (u *streamUsecase) CancelSession(ctx context.Context, tenantID, sessionID, actorID string, req domain.TransitionRequest) (*domain.StreamSession, error) {
	return u.transition(ctx, tenantID, sessionID,
		[]domain.StreamStatus{domain.StatusDraft, domain.StatusScheduled, domain.StatusPreparing, domain.StatusReady},
		domain.StatusCanceled,
		actorID,
		defaultReason(req.Reason, "canceled"),
		domain.EventSessionCanceled,
		domain.StatusPatch{
			CancellationReason: defaultReason(req.Reason, "canceled"),
			Metadata:           cloneMetadata(req.Metadata),
		},
	)
}

func (u *streamUsecase) FailSession(ctx context.Context, tenantID, sessionID, actorID string, req domain.FailSessionRequest) (*domain.StreamSession, error) {
	reason := strings.TrimSpace(req.Reason)
	if reason == "" {
		return nil, fmt.Errorf("%w: failure reason is required", domain.ErrValidation)
	}

	now := u.clock.Now()
	return u.probed(ctx, tenantID, sessionID, func(probe string) (*domain.StreamSession, error) {
		return u.readinessTransition(ctx, tenantID, sessionID, domain.StatusFailed, actorID, reason,
			domain.EventSessionFailed,
			domain.StatusPatch{
				FailureReason: reason,
				ActualEndAt:   &now,
				Metadata:      cloneMetadata(req.Metadata),
			},
			u.businessEndCheck(probe, domain.StatusPreparing, domain.StatusReady, domain.StatusLive, domain.StatusPaused, domain.StatusEnding),
		)
	})
}

func (u *streamUsecase) EmergencyStop(ctx context.Context, tenantID, sessionID, actorID string, req domain.EmergencyStopSessionRequest) (*domain.StreamSession, error) {
	reason := strings.TrimSpace(req.Reason)
	if reason == "" {
		return nil, fmt.Errorf("%w: emergency stop reason is required", domain.ErrValidation)
	}

	severity := req.Severity
	if severity == "" {
		severity = domain.EmergencyStopSeverityCritical
	}
	if !severity.Valid() {
		return nil, fmt.Errorf("%w: invalid emergency stop severity %q", domain.ErrValidation, req.Severity)
	}

	source := strings.TrimSpace(req.Source)
	if source == "" {
		source = emergencyStopDefaultSource
	}

	now := u.clock.Now()
	session, err := u.repo.GetSession(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}

	if session.Status.Terminal() && !(session.Status == domain.StatusFailed && session.FailureReason == reasonEmergencyStop) {
		return nil, domain.ErrTerminalSession
	}

	// P0-FB-016: a P0 stream ends as ending(merchant_emergency_end), never
	// failed; the lifecycle consumer tears the Runtime down on stop_requested.
	p0, err := u.p0EmergencyStop(ctx, tenantID, sessionID, actorID, emergencyStopMetadata(req.Metadata, map[string]any{
		"reason": reason, "severity": severity, "source": source, "actor_id": strings.TrimSpace(actorID),
		"requested_at": now, "session_status_before": session.Status,
		"correlation_id": strings.TrimSpace(req.CorrelationID), "idempotency_key": strings.TrimSpace(req.IdempotencyKey),
	}))
	if !errors.Is(err, errLegacyEmergencyStop) {
		if err != nil && session.Status == domain.StatusEnding && errors.Is(err, domain.ErrInvalidStatusTransition) {
			return session, nil // already ending: idempotent
		}
		return p0, err
	}

	runtimeResult := u.terminateRuntimeWithResult(ctx, tenantID, sessionID)
	if session.Status == domain.StatusFailed && session.FailureReason == reasonEmergencyStop {
		return session, nil
	}

	metadata := emergencyStopMetadata(req.Metadata, map[string]any{
		"reason":                reason,
		"severity":              severity,
		"source":                source,
		"actor_id":              strings.TrimSpace(actorID),
		"requested_at":          now,
		"session_status_before": session.Status,
		"runtime_attempted":     runtimeResult.Attempted,
		"runtime_status":        runtimeResult.Status,
		"runtime_error":         runtimeResult.Error,
		"correlation_id":        strings.TrimSpace(req.CorrelationID),
		"idempotency_key":       strings.TrimSpace(req.IdempotencyKey),
		"external_session_id":   session.ExternalSessionID,
		"platform":              session.Platform,
		"platform_account_id":   session.PlatformAccountID,
		"ai_host_id":            session.AIHostID,
		"ai_host_config_id":     session.AIHostConfigID,
		"scheduled_start_at":    session.ScheduledStartAt,
		"scheduled_end_at":      session.ScheduledEndAt,
		"actual_start_at":       session.ActualStartAt,
	})

	stopped, err := u.transition(ctx, tenantID, sessionID,
		[]domain.StreamStatus{domain.StatusDraft, domain.StatusScheduled, domain.StatusPreparing, domain.StatusReady, domain.StatusLive, domain.StatusPaused, domain.StatusEnding},
		domain.StatusFailed,
		actorID,
		reason,
		domain.EventSessionEmergencyStopped,
		domain.StatusPatch{
			FailureReason: reasonEmergencyStop,
			ActualEndAt:   &now,
			Metadata:      metadata,
		},
	)
	if err != nil {
		if errors.Is(err, domain.ErrInvalidStatusTransition) {
			current, loadErr := u.repo.GetSession(ctx, tenantID, sessionID)
			if loadErr == nil && current.Status == domain.StatusFailed && current.FailureReason == reasonEmergencyStop {
				return current, nil
			}
		}
		return nil, err
	}
	return stopped, nil
}
