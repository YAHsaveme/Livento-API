package usecase

import (
	"context"
	"fmt"
	"github.com/google/uuid"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"strings"
	"time"
)

func (u *streamUsecase) PrepareDueSessions(ctx context.Context, leadTime time.Duration, limit int) ([]*domain.StreamSession, error) {
	limit = u.schedulerBatchLimit(limit)
	if leadTime < 0 {
		leadTime = 0
	}

	now := u.clock.Now()
	horizon := now.Add(leadTime)
	sessions, err := u.repo.ClaimSessionsForPreparation(ctx, now, horizon, limit)
	if err != nil {
		return nil, err
	}
	for _, session := range sessions {
		u.publish(ctx, domain.EventSessionPrepareRequested, session, schedulerActor, reasonScheduledStartDue, schedulerMetadata(nil))
	}
	return sessions, nil
}

func (u *streamUsecase) RequestOverdueStops(ctx context.Context, limit int) ([]*domain.StreamSession, error) {
	limit = u.schedulerBatchLimit(limit)
	sessions, err := u.repo.ClaimSessionsForEnding(ctx, u.clock.Now(), limit)
	if err != nil {
		return nil, err
	}
	for _, session := range sessions {
		u.publish(ctx, domain.EventSessionStopRequested, session, schedulerActor, reasonScheduledEndReached, schedulerMetadata(nil))
		u.afterTerminalCommit(ctx, session.TenantID, session.ID, false, true)
	}
	return sessions, nil
}

func (u *streamUsecase) FailStalePreparingSessions(ctx context.Context, timeout time.Duration, limit int) ([]*domain.StreamSession, error) {
	if timeout <= 0 {
		return nil, nil
	}

	limit = u.schedulerBatchLimit(limit)
	now := u.clock.Now()
	cutoff := now.Add(-timeout)
	sessions, err := u.repo.ClaimStalePreparingSessions(ctx, now, cutoff, limit)
	if err != nil {
		return nil, err
	}

	metadata := schedulerMetadata(map[string]any{
		schedulerMetadataTimeoutStatus: domain.StatusPreparing,
		"timeout":                      timeout.String(),
	})
	for _, session := range sessions {
		u.terminateRuntime(ctx, session.TenantID, session.ID)
		u.publish(ctx, domain.EventSessionFailed, session, schedulerActor, reasonPreparationTimeout, metadata)
	}
	return sessions, nil
}

func (u *streamUsecase) FailStaleReadySessions(ctx context.Context, timeout time.Duration, limit int) ([]*domain.StreamSession, error) {
	if timeout <= 0 {
		return nil, nil
	}

	limit = u.schedulerBatchLimit(limit)
	now := u.clock.Now()
	cutoff := now.Add(-timeout)
	sessions, err := u.repo.ClaimStaleReadySessions(ctx, now, cutoff, limit)
	if err != nil {
		return nil, err
	}

	metadata := schedulerMetadata(map[string]any{
		schedulerMetadataTimeoutStatus: domain.StatusReady,
		"timeout":                      timeout.String(),
	})
	for _, session := range sessions {
		u.terminateRuntime(ctx, session.TenantID, session.ID)
		u.publish(ctx, domain.EventSessionFailed, session, schedulerActor, reasonReadyTimeout, metadata)
	}
	return sessions, nil
}

func (u *streamUsecase) FailStaleEndingSessions(ctx context.Context, timeout time.Duration, limit int) ([]*domain.StreamSession, error) {
	if timeout <= 0 {
		return nil, nil
	}

	limit = u.schedulerBatchLimit(limit)
	now := u.clock.Now()
	cutoff := now.Add(-timeout)
	sessions, err := u.repo.ClaimStaleEndingSessions(ctx, now, cutoff, limit)
	if err != nil {
		return nil, err
	}

	metadata := schedulerMetadata(map[string]any{
		schedulerMetadataTimeoutStatus: domain.StatusEnding,
		"timeout":                      timeout.String(),
	})
	for _, session := range sessions {
		u.terminateRuntime(ctx, session.TenantID, session.ID)
		u.publish(ctx, domain.EventSessionFailed, session, schedulerActor, reasonEndingTimeout, metadata)
	}
	return sessions, nil
}

func (u *streamUsecase) ListSessionEvents(ctx context.Context, tenantID, sessionID string, limit int) ([]*domain.StatusEvent, error) {
	if limit <= 0 {
		limit = u.options.DefaultListPageLimit
	}
	if limit > maxListLimit {
		limit = maxListLimit
	}
	return u.repo.ListSessionEvents(ctx, tenantID, sessionID, limit)
}

func (u *streamUsecase) ListSessionCast(ctx context.Context, tenantID, sessionID string) ([]domain.StreamCastMember, error) {
	if strings.TrimSpace(tenantID) == "" || strings.TrimSpace(sessionID) == "" {
		return nil, fmt.Errorf("%w: tenant_id and session_id are required", domain.ErrValidation)
	}
	if _, err := u.repo.GetSession(ctx, tenantID, sessionID); err != nil {
		return nil, err
	}
	return u.repo.ListSessionCast(ctx, tenantID, sessionID)
}

func (u *streamUsecase) ReplaceSessionCast(
	ctx context.Context,
	tenantID string,
	sessionID string,
	actorID string,
	req domain.ReplaceSessionCastRequest,
) (*domain.StreamSession, error) {
	session, err := u.repo.GetSession(ctx, strings.TrimSpace(tenantID), strings.TrimSpace(sessionID))
	if err != nil {
		return nil, err
	}
	if session.Status != domain.StatusDraft && session.Status != domain.StatusScheduled {
		return nil, fmt.Errorf("%w: cast can only change while a session is draft or scheduled", domain.ErrInvalidStatusTransition)
	}
	now := u.clock.Now()
	cast, err := normalizeStreamCast(session, actorID, req.Members, now)
	if err != nil {
		return nil, err
	}
	if sameStreamCast(session.Cast, cast) {
		return session, nil
	}
	previousCast, err := u.repo.ReplaceSessionCast(ctx, session.TenantID, session.ID, strings.TrimSpace(actorID), cast, now)
	if err != nil {
		return nil, err
	}
	updated, err := u.repo.GetSession(ctx, session.TenantID, session.ID)
	if err != nil {
		return nil, err
	}
	// The cast is replaced in place, so the event is the audit trail of who changed which presenter and voice.
	u.publish(ctx, "stream.session.cast_updated", updated, actorID, "cast_updated", map[string]any{
		"cast_size": len(cast),
		"before":    castAudit(previousCast),
		"after":     castAudit(cast), // the cast this call wrote, not a later re-read another change may have replaced
	})
	return updated, nil
}

func (u *streamUsecase) schedulerBatchLimit(limit int) int {
	if limit <= 0 {
		return u.options.DefaultListPageLimit
	}
	if limit > maxListLimit {
		return maxListLimit
	}
	return limit
}

// terminateRuntime is the post-commit cleanup of the sweepers: stop egress and close the room.
func (u *streamUsecase) terminateRuntime(ctx context.Context, tenantID, sessionID string) {
	u.afterTerminalCommit(ctx, tenantID, sessionID, true, true)
}

func (u *streamUsecase) terminateRuntimeWithResult(ctx context.Context, tenantID, sessionID string) runtimeTerminationResult {
	if u.engine == nil {
		return runtimeTerminationResult{Attempted: false, Status: runtimeTerminationSkipped}
	}
	if err := u.cleanupEgress(ctx, tenantID, sessionID, true, false); err != nil {
		return runtimeTerminationResult{Attempted: true, Status: runtimeTerminationFailed, Error: egressErrClass(err)}
	}
	return runtimeTerminationResult{Attempted: true, Status: runtimeTerminationSucceeded}
}

func (u *streamUsecase) transition(
	ctx context.Context,
	tenantID string,
	sessionID string,
	allowedFrom []domain.StreamStatus,
	to domain.StreamStatus,
	actorID string,
	reason string,
	eventType string,
	patch domain.StatusPatch,
) (*domain.StreamSession, error) {
	patch.ActorID = strings.TrimSpace(actorID)
	patch.Reason = strings.TrimSpace(reason)
	patch.OccurredAt = u.clock.Now()

	session, err := u.repo.TransitionSession(ctx, tenantID, sessionID, allowedFrom, to, patch)
	if err != nil {
		return nil, err
	}
	u.publish(ctx, eventType, session, actorID, reason, patch.Metadata)
	if egressCleanupStatus(to) {
		u.afterTerminalCommit(ctx, tenantID, sessionID, false, false)
	}
	return session, nil
}

func (u *streamUsecase) validateSession(session *domain.StreamSession, now time.Time, allowPastStart bool) error {
	if strings.TrimSpace(session.TenantID) == "" {
		return fmt.Errorf("%w: tenant_id is required", domain.ErrValidation)
	}
	if strings.TrimSpace(session.AIHostID) == "" {
		return fmt.Errorf("%w: ai_host_id is required", domain.ErrValidation)
	}
	if strings.TrimSpace(session.AIHostConfigID) == "" {
		return fmt.Errorf("%w: ai_host_config_id is required", domain.ErrValidation)
	}
	if strings.TrimSpace(session.Title) == "" {
		return fmt.Errorf("%w: title is required", domain.ErrValidation)
	}
	// Guided and duplicated projects are valid drafts before the channel step.
	// A destination account becomes mandatory once the session leaves draft.
	if strings.TrimSpace(session.PlatformAccountID) == "" && session.Status != domain.StatusDraft {
		return fmt.Errorf("%w: platform_account_id is required", domain.ErrValidation)
	}
	if !domain.IsValidPlatform(session.Platform) {
		return fmt.Errorf("%w: unsupported platform %q", domain.ErrValidation, session.Platform)
	}
	if session.Platform == domain.PlatformFacebook {
		if strings.TrimSpace(session.PlatformConnectionID) == "" {
			return fmt.Errorf("%w: platform_connection_id is required for Facebook", domain.ErrValidation)
		}
		if _, err := uuid.Parse(session.PlatformConnectionID); err != nil {
			return fmt.Errorf("%w: platform_connection_id must be a UUID", domain.ErrValidation)
		}
		if session.AutoStart {
			return fmt.Errorf("%w: Facebook sessions cannot auto-start during provisioning", domain.ErrValidation)
		}
	}
	if !session.Status.Valid() {
		return fmt.Errorf("%w: %s", domain.ErrInvalidStatus, session.Status)
	}
	if session.Status.Terminal() {
		return fmt.Errorf("%w: cannot create or edit terminal sessions", domain.ErrTerminalSession)
	}
	if session.ScheduledStartAt.IsZero() {
		return fmt.Errorf("%w: scheduled_start_at is required", domain.ErrValidation)
	}
	if !allowPastStart && session.ScheduledStartAt.Before(now.Add(-u.options.StartGracePeriod)) {
		return fmt.Errorf("%w: scheduled_start_at is too far in the past", domain.ErrValidation)
	}
	if session.ScheduledEndAt != nil {
		if !session.ScheduledEndAt.After(session.ScheduledStartAt) {
			return fmt.Errorf("%w: scheduled_end_at must be after scheduled_start_at", domain.ErrValidation)
		}
		if u.options.DefaultMaxDuration > 0 && session.ScheduledEndAt.Sub(session.ScheduledStartAt) > u.options.DefaultMaxDuration {
			return fmt.Errorf("%w: scheduled duration exceeds %s", domain.ErrValidation, u.options.DefaultMaxDuration)
		}
	}
	if len(session.Cast) == 0 {
		return fmt.Errorf("%w: at least one cast member is required", domain.ErrValidation)
	}
	return validateStudioLayoutMetadata(session.Metadata)
}

func (u *streamUsecase) validateRunnable(session *domain.StreamSession) error {
	if session.Status.Terminal() {
		return domain.ErrTerminalSession
	}
	if session.AIHostID == "" || session.AIHostConfigID == "" {
		return fmt.Errorf("%w: ai host and config must be pinned before start", domain.ErrValidation)
	}
	if session.Platform != domain.PlatformTikTok && session.Platform != domain.PlatformFacebook {
		return fmt.Errorf("%w: unsupported platform %q", domain.ErrValidation, session.Platform)
	}
	if session.Platform == domain.PlatformFacebook && session.PlatformConnectionID == "" {
		return domain.ErrPlatformBindingDenied
	}
	if session.PlatformAccountID == "" || session.PlatformAccountID == "pending-connection" {
		return fmt.Errorf("%w: platform_account_id is required before start", domain.ErrValidation)
	}
	return nil
}

func (u *streamUsecase) publish(ctx context.Context, eventType string, session *domain.StreamSession, actorID, reason string, metadata map[string]any) {
	castSize := len(session.Cast)
	if castSize == 0 && strings.TrimSpace(session.AIHostID) != "" {
		castSize = 1
	}
	payload := map[string]any{
		"status":                 session.Status,
		"ai_host_id":             session.AIHostID,
		"ai_host_config_id":      session.AIHostConfigID,
		"platform":               session.Platform,
		"platform_account_id":    session.PlatformAccountID,
		"platform_connection_id": session.PlatformConnectionID,
		"scheduled_start_at":     session.ScheduledStartAt,
		"auto_start":             session.AutoStart,
		"cast_size":              castSize,
	}
	if session.ScheduledEndAt != nil {
		payload["scheduled_end_at"] = session.ScheduledEndAt
	}
	if session.ActualStartAt != nil {
		payload["actual_start_at"] = session.ActualStartAt
	}
	if session.ActualEndAt != nil {
		payload["actual_end_at"] = session.ActualEndAt
	}
	if session.ExternalSessionID != "" {
		payload["external_session_id"] = session.ExternalSessionID
	}
	if actorID != "" {
		payload["actor_id"] = actorID
	}
	if reason != "" {
		payload["reason"] = reason
	}
	if len(metadata) > 0 {
		payload["metadata"] = cloneMetadata(metadata)
	}

	_ = u.publisher.PublishSessionEvent(ctx, domain.StreamLifecycleEvent{
		EventType:    eventType,
		EventVersion: "1.0",
		TenantID:     session.TenantID,
		SessionID:    session.ID,
		OccurredAt:   u.clock.Now(),
		Payload:      payload,
	})
}

func castAudit(cast []domain.StreamCastMember) []map[string]any {
	out := make([]map[string]any, 0, len(cast))
	for _, member := range cast {
		out = append(out, map[string]any{
			"ai_host_id":        member.AIHostID,
			"avatar_catalog_id": member.AvatarCatalogID,
			"voice_id":          member.VoiceID,
			"role":              member.Role,
		})
	}
	return out
}
