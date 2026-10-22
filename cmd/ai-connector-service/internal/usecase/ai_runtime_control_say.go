package usecase

import (
	"context"
	"fmt"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
	"strings"
	"unicode/utf8"
)

func (u *aiRuntimeControlUsecase) Say(ctx context.Context, tenantID, streamSessionID string, req domain.AIRuntimeSayRequest) (*domain.AIRuntimeSayResponse, error) {
	if err := u.rejectDirectInput(ctx, tenantID, streamSessionID, "say"); err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.Text) == "" || !runtimeStringLengthBetween(req.Text, 1, maxRuntimeSayLength) {
		return nil, fmt.Errorf("%w: text must contain 1-%d characters", domain.ErrValidation, maxRuntimeSayLength)
	}
	session, err := u.activeSession(ctx, tenantID, streamSessionID)
	if err != nil {
		return nil, err
	}
	response, err := u.runtime().Say(ctx, session.RuntimeSessionID, req)
	if err != nil {
		return nil, err
	}
	return &response, nil
}

func (u *aiRuntimeControlUsecase) Interrupt(ctx context.Context, tenantID, streamSessionID string) error {
	session, err := u.activeSession(ctx, tenantID, streamSessionID)
	if err != nil {
		return err
	}
	// A P0 interrupt must be an audited execution command with applied truth,
	// but only once the rescue switch is on for a Facebook P0 session.
	if u.p0RescueActive(ctx, tenantID, streamSessionID, session) {
		return domain.ErrUseExecutionCommand
	}
	return u.runtime().Interrupt(ctx, session.RuntimeSessionID)
}

// p0RescueActive: the P0 rescue routing applies only to a session that was
// marked rescue-enabled at start (Facebook P0 with LIVENTO_P0_RESCUE_COMMANDS
// on then). Unmarked sessions, other platforms and pre-switch sessions keep
// the legacy behavior; the live switch is deliberately not re-read.
func (u *aiRuntimeControlUsecase) p0RescueActive(ctx context.Context, tenantID, streamSessionID string, session *domain.AIRuntimeSession) bool {
	if session == nil || session.Metadata["execution_contract"] != executioncontract.Version || session.Metadata["execution_rescue"] != true {
		return false
	}
	binding, err := u.sessions.GetStreamBinding(ctx, tenantID, streamSessionID)
	return err == nil && binding != nil && strings.EqualFold(binding.Platform, "facebook")
}

// GuardLegacyStop is used only by the tenant facade /stop. On a P0 session it
// allows pre-live and post-end cleanup but refuses an untracked stop of live
// speech (or when the phase cannot be read). Internal lifecycle Stop is not
// guarded.
func (u *aiRuntimeControlUsecase) GuardLegacyStop(ctx context.Context, tenantID, streamSessionID string) error {
	session, err := u.GetSession(ctx, tenantID, streamSessionID)
	if err != nil || !u.p0RescueActive(ctx, tenantID, streamSessionID, session) {
		return nil // legacy/off/non-Facebook session, or Stop reports the lookup error itself
	}
	state, _, err := u.GetExecution(ctx, tenantID, streamSessionID)
	if err != nil {
		// Phase unreadable: fail closed only for a live/paused stream; an
		// orphaned or pre-live/ended one must stay cleanable through the facade.
		binding, bErr := u.sessions.GetStreamBinding(ctx, tenantID, streamSessionID)
		if bErr == nil && binding != nil {
			switch strings.ToLower(strings.TrimSpace(binding.StreamStatus)) {
			case "live", "paused":
				return domain.ErrUseExecutionCommand
			}
			return nil
		}
		return domain.ErrUseExecutionCommand
	}
	switch state.Phase {
	case executioncontract.Preparing, executioncontract.Ready, executioncontract.Ending, executioncontract.Ended, executioncontract.Failed:
		return nil
	}
	return domain.ErrUseExecutionCommand
}

func (u *aiRuntimeControlUsecase) Stop(ctx context.Context, tenantID, streamSessionID string) (*domain.AIRuntimeSession, error) {
	session, err := u.activeSession(ctx, tenantID, streamSessionID)
	if err != nil {
		return nil, err
	}
	now := u.clock()
	if _, err := u.sessions.MarkRuntimeSessionStatus(ctx, tenantID, streamSessionID, domain.AIRuntimeSessionStatusStopping, "", now); err != nil {
		return nil, err
	}
	if err := u.stopRuntimeMembers(ctx, runtimeMembersForSession(session)); err != nil {
		_, _ = u.sessions.MarkRuntimeSessionStatus(
			context.WithoutCancel(ctx),
			tenantID,
			streamSessionID,
			domain.AIRuntimeSessionStatusActive,
			sanitizeRuntimeError(err),
			u.clock(),
		)
		return nil, err
	}
	stopped, err := u.sessions.MarkRuntimeSessionStatus(ctx, tenantID, streamSessionID, domain.AIRuntimeSessionStatusStopped, "", u.clock())
	if err != nil {
		return nil, err
	}
	u.observer.Stop(streamSessionID)
	return stopped, nil
}

func (u *aiRuntimeControlUsecase) Attach(ctx context.Context, tenantID, streamSessionID string, req domain.AIRuntimeAttachRequest) (map[string]any, error) {
	if err := u.rejectDirectInput(ctx, tenantID, streamSessionID, "attach"); err != nil {
		return nil, err
	}
	if len(req.Products) == 0 || len(req.Products) > maxRuntimeProducts {
		return nil, fmt.Errorf("%w: products must contain 1-%d items", domain.ErrValidation, maxRuntimeProducts)
	}
	if err := validateRuntimeProducts(req.Products); err != nil {
		return nil, err
	}
	session, err := u.activeSession(ctx, tenantID, streamSessionID)
	if err != nil {
		return nil, err
	}
	return u.runtime().Attach(ctx, session.RuntimeSessionID, req)
}

func (u *aiRuntimeControlUsecase) Events(ctx context.Context, tenantID, streamSessionID string, req domain.AIRuntimeEventsRequest) (*domain.AIRuntimeEventsResponse, error) {
	if err := u.rejectDirectInput(ctx, tenantID, streamSessionID, "events"); err != nil {
		return nil, err
	}
	if len(req.Events) == 0 || len(req.Events) > maxRuntimeCommentBatch {
		return nil, fmt.Errorf("%w: events must contain 1-%d items", domain.ErrValidation, maxRuntimeCommentBatch)
	}
	seen := make(map[string]struct{}, len(req.Events))
	for i := range req.Events {
		event := &req.Events[i]
		event.EventID = strings.TrimSpace(event.EventID)
		event.Platform = strings.ToLower(strings.TrimSpace(event.Platform))
		event.SourceStreamID = strings.TrimSpace(event.SourceStreamID)
		if event.EventID == "" || event.Platform == "" || event.SourceStreamID == "" || event.OccurredAt <= 0 {
			return nil, fmt.Errorf("%w: every event requires event_id, platform, source_stream_id and occurred_at", domain.ErrValidation)
		}
		if _, exists := seen[event.EventID]; exists {
			return nil, fmt.Errorf("%w: duplicate event_id %q", domain.ErrValidation, event.EventID)
		}
		seen[event.EventID] = struct{}{}
		switch event.Type {
		case "viewer.comment":
			if strings.TrimSpace(event.Payload.Text) == "" || !utf8.ValidString(event.Payload.Text) || !runtimeStringLengthBetween(event.Payload.Text, 1, maxRuntimeChatLength) {
				return nil, fmt.Errorf("%w: comment text must contain 1-%d characters", domain.ErrValidation, maxRuntimeChatLength)
			}
			if event.ContractVersion == "p0.v1" && (event.TenantID == "" || event.BusinessSessionID == "" || event.ConnectedAccountID == "" || event.ExternalSessionID == "" || event.SourceMessageID == "" || event.ModerationRef == "" || event.Viewer == nil || event.Viewer.ViewerID == "") {
				return nil, fmt.Errorf("%w: p0.v1 event provenance is incomplete", domain.ErrValidation)
			}
		case "viewer.join", "viewer.follow", "viewer.like":
		default:
			return nil, fmt.Errorf("%w: unsupported event type %q", domain.ErrValidation, event.Type)
		}
	}
	session, err := u.activeSession(ctx, tenantID, streamSessionID)
	if err != nil {
		return nil, err
	}
	for _, event := range req.Events {
		if event.ContractVersion != "p0.v1" {
			continue
		}
		binding, err := u.sessions.GetStreamBinding(ctx, tenantID, streamSessionID)
		if err != nil || binding == nil || event.TenantID != tenantID || event.BusinessSessionID != streamSessionID ||
			event.SourceStreamID != streamSessionID || !strings.EqualFold(event.Platform, binding.Platform) ||
			event.ConnectedAccountID != binding.ConnectedAccountID || event.ExternalSessionID != binding.ExternalSessionID {
			return nil, fmt.Errorf("%w: p0.v1 event binding mismatch", domain.ErrValidation)
		}
	}
	response, err := u.runtime().Events(ctx, session.RuntimeSessionID, req)
	if err != nil {
		return nil, err
	}
	return &response, nil
}

func (u *aiRuntimeControlUsecase) ApplyConfig(ctx context.Context, tenantID, streamSessionID string, req domain.AIRuntimeRuntimeConfig) (*domain.AIRuntimeConfigResponse, error) {
	if req.CommentRate != nil && (*req.CommentRate < 0.2 || *req.CommentRate > 5) {
		return nil, fmt.Errorf("%w: comment_rate must be between 0.2 and 5", domain.ErrValidation)
	}
	if req.DemandPivotEnterShare != nil && (*req.DemandPivotEnterShare <= 0 || *req.DemandPivotEnterShare > 1) {
		return nil, fmt.Errorf("%w: demand_pivot_enter_share must be in (0,1]", domain.ErrValidation)
	}
	if req.DemandPivotExitShare != nil && (*req.DemandPivotExitShare <= 0 || *req.DemandPivotExitShare > 1) {
		return nil, fmt.Errorf("%w: demand_pivot_exit_share must be in (0,1]", domain.ErrValidation)
	}
	if req.DemandPivotEnterShare != nil && req.DemandPivotExitShare != nil && *req.DemandPivotExitShare >= *req.DemandPivotEnterShare {
		return nil, fmt.Errorf("%w: pivot shares must satisfy exit < enter", domain.ErrValidation)
	}
	session, err := u.activeSession(ctx, tenantID, streamSessionID)
	if err != nil {
		return nil, err
	}
	response, err := u.runtime().ApplyConfig(ctx, session.RuntimeSessionID, req)
	if err != nil {
		return nil, err
	}
	return &response, nil
}

func (u *aiRuntimeControlUsecase) BindScriptSet(ctx context.Context, tenantID, streamSessionID string, req domain.AIRuntimeScriptSetBindingRequest) (map[string]any, error) {
	req.ScriptSetID = strings.TrimSpace(req.ScriptSetID)
	req.TenantID = strings.TrimSpace(req.TenantID)
	req.BusinessSessionID = strings.TrimSpace(req.BusinessSessionID)
	if req.ScriptSetID == "" || utf8.RuneCountInString(req.ScriptSetID) > 128 {
		return nil, fmt.Errorf("%w: script_set_id must contain 1-128 characters", domain.ErrValidation)
	}
	if req.TenantID != "" && req.TenantID != tenantID {
		return nil, fmt.Errorf("%w: script set tenant scope mismatch", domain.ErrAIRuntimeInvalidTransition)
	}
	if req.BusinessSessionID != "" && req.BusinessSessionID != streamSessionID {
		return nil, fmt.Errorf("%w: script set business session scope mismatch", domain.ErrAIRuntimeInvalidTransition)
	}
	session, err := u.activeSession(ctx, tenantID, streamSessionID)
	if err != nil {
		return nil, err
	}
	readiness, err := u.runtime().Readiness(ctx)
	if err != nil {
		return nil, err
	}
	capabilities := executioncontract.Capabilities{Version: readiness.Capabilities.Version, Available: readiness.Capabilities.Available}
	if !readiness.OK || !capabilities.Supports("content.approved_speech.v1") {
		return nil, fmt.Errorf("%w: approved speech capability required", domain.ErrAIRuntimeUnavailable)
	}
	// Scope comes from the authenticated business session, never caller omission.
	req.TenantID, req.BusinessSessionID = tenantID, streamSessionID
	result, err := u.runtime().BindScriptSet(ctx, session.RuntimeSessionID, req)
	if err != nil {
		return nil, err
	}
	bound, ok := result["binding"].(map[string]any)
	if !ok || result["ok"] != true || result["session_id"] != session.RuntimeSessionID || bound["script_set_id"] != req.ScriptSetID {
		return nil, fmt.Errorf("%w: invalid approved binding receipt", domain.ErrValidation)
	}
	// Runtime resolves products/facts exclusively from the approved binding.
	// An empty transport catalog cannot introduce raw facts. Attach stays dormant. The platform
	// event binding rides along: without it the Runtime rejects every P0 viewer comment
	// (p0_binding_missing) and the KOL never sees the audience.
	attach := domain.AIRuntimeAttachRequest{
		Products:             []domain.AIRuntimeProduct{},
		PlatformEventBinding: u.platformEventBinding(ctx, tenantID, streamSessionID),
	}
	if _, err := u.runtime().Attach(ctx, session.RuntimeSessionID, attach); err != nil {
		return nil, fmt.Errorf("attach approved execution envelope: %w", err)
	}
	return result, nil
}

// platformEventBinding is the server-derived P0 comment binding of the stream session, or nil
// while the session has no platform account or external live id yet.
func (u *aiRuntimeControlUsecase) platformEventBinding(ctx context.Context, tenantID, streamSessionID string) *domain.AIRuntimePlatformEventBinding {
	binding, err := u.sessions.GetStreamBinding(ctx, tenantID, streamSessionID)
	if err != nil || binding == nil {
		return nil
	}
	platform := strings.ToLower(strings.TrimSpace(binding.Platform))
	account := strings.TrimSpace(binding.ConnectedAccountID)
	external := strings.TrimSpace(binding.ExternalSessionID)
	if platform == "" || account == "" || external == "" {
		return nil
	}
	return &domain.AIRuntimePlatformEventBinding{
		ContractVersion:    "p0.v1",
		TenantID:           tenantID,
		BusinessSessionID:  streamSessionID,
		Platform:           platform,
		ConnectedAccountID: account,
		ExternalSessionID:  external,
	}
}

func (u *aiRuntimeControlUsecase) Ingest(ctx context.Context, tenantID, streamSessionID string, req domain.AIRuntimeIngestRequest) (map[string]any, error) {
	if err := u.rejectDirectInput(ctx, tenantID, streamSessionID, "ingest"); err != nil {
		return nil, err
	}
	if len(req.Comments) == 0 || len(req.Comments) > maxRuntimeCommentBatch {
		return nil, fmt.Errorf("%w: comments must contain 1-%d items", domain.ErrValidation, maxRuntimeCommentBatch)
	}
	for _, comment := range req.Comments {
		if !runtimeStringLengthBetween(strings.TrimSpace(comment.Text), 1, maxRuntimeChatLength) {
			return nil, fmt.Errorf("%w: each comment must contain 1-%d characters", domain.ErrValidation, maxRuntimeChatLength)
		}
	}
	now := float64(u.clock().UnixMilli()) / 1000
	events := make([]domain.AIRuntimePlatformEvent, 0, len(req.Comments))
	for index, comment := range req.Comments {
		occurredAt := now
		if comment.T != nil {
			occurredAt = *comment.T
		}
		events = append(events, domain.AIRuntimePlatformEvent{
			EventID:        "legacy-ingest-" + shortHash(streamSessionID, fmt.Sprint(index), fmt.Sprint(occurredAt), comment.Text),
			Platform:       "livento",
			SourceStreamID: streamSessionID,
			OccurredAt:     occurredAt,
			Type:           "viewer.comment",
			Viewer:         &domain.AIRuntimeViewerReference{ViewerID: "legacy-viewer"},
			Payload:        domain.AIRuntimeEventPayload{Text: comment.Text},
		})
	}
	result, err := u.Events(ctx, tenantID, streamSessionID, domain.AIRuntimeEventsRequest{Events: events})
	if err != nil {
		return nil, err
	}
	return map[string]any{"events": result.Events, "accepted": result.Accepted, "duplicate": result.Duplicate, "rejected": result.Rejected}, nil
}

func (u *aiRuntimeControlUsecase) Chat(ctx context.Context, tenantID, streamSessionID string, req domain.AIRuntimeChatRequest) (*domain.AIRuntimeChatResponse, error) {
	if err := u.rejectDirectInput(ctx, tenantID, streamSessionID, "chat"); err != nil {
		return nil, err
	}
	req.Text = strings.TrimSpace(req.Text)
	req.Author = strings.TrimSpace(req.Author)
	if req.Author == "" {
		req.Author = "viewer"
	}
	if !runtimeStringLengthBetween(req.Text, 1, maxRuntimeChatLength) {
		return nil, fmt.Errorf("%w: text must contain 1-%d characters", domain.ErrValidation, maxRuntimeChatLength)
	}
	if !runtimeStringLengthBetween(req.Author, 1, maxRuntimeChatAuthorLength) {
		return nil, fmt.Errorf("%w: author must contain 1-%d characters", domain.ErrValidation, maxRuntimeChatAuthorLength)
	}
	eventID := "studio-chat-" + shortHash(streamSessionID, fmt.Sprint(req.TS), req.Author, req.Text)
	occurredAt := float64(u.clock().UnixMilli()) / 1000
	if req.TS != nil {
		occurredAt = *req.TS
	}
	result, err := u.Events(ctx, tenantID, streamSessionID, domain.AIRuntimeEventsRequest{Events: []domain.AIRuntimePlatformEvent{{
		EventID:        eventID,
		Platform:       "livento-studio",
		SourceStreamID: streamSessionID,
		OccurredAt:     occurredAt,
		Type:           "viewer.comment",
		Viewer:         &domain.AIRuntimeViewerReference{ViewerID: req.Author, DisplayName: req.Author},
		Payload:        domain.AIRuntimeEventPayload{Text: req.Text},
	}}})
	if err != nil {
		return nil, err
	}
	response := &domain.AIRuntimeChatResponse{Accepted: result.Accepted > 0}
	if len(result.Events) > 0 {
		response.CommentID = result.Events[0].CommentID
	}
	return response, nil
}

func (u *aiRuntimeControlUsecase) CreatePlan(ctx context.Context, tenantID, streamSessionID string, req domain.AIRuntimePlanRequest) (*domain.AIRuntimePlanResponse, error) {
	if err := u.rejectDirectInput(ctx, tenantID, streamSessionID, "plan_create"); err != nil {
		return nil, err
	}
	if len(req.Products) > maxRuntimeProducts {
		return nil, fmt.Errorf("%w: products exceeds %d items", domain.ErrValidation, maxRuntimeProducts)
	}
	if err := validateRuntimeProducts(req.Products); err != nil {
		return nil, err
	}
	req.Persona = strings.TrimSpace(req.Persona)
	if utf8.RuneCountInString(req.Persona) > maxRuntimePersonaLength {
		return nil, fmt.Errorf("%w: persona exceeds %d characters", domain.ErrValidation, maxRuntimePersonaLength)
	}
	session, err := u.activeSession(ctx, tenantID, streamSessionID)
	if err != nil {
		return nil, err
	}
	response, err := u.runtime().CreatePlan(ctx, session.RuntimeSessionID, req)
	if err != nil {
		return nil, err
	}
	return &response, nil
}

func (u *aiRuntimeControlUsecase) MintMediaToken(ctx context.Context, tenantID, streamSessionID string) (*domain.AIRuntimeMediaToken, error) {
	session, err := u.activeSession(ctx, tenantID, streamSessionID)
	if err != nil {
		return nil, err
	}
	members := runtimeMembersForSession(session)
	if len(members) == 0 {
		return nil, domain.ErrAIRuntimeInvalidTransition
	}
	primary := members[0]
	for _, member := range members {
		if member.Role == "primary" {
			primary = member
			break
		}
	}
	media, err := u.runtime().MintMediaToken(ctx, primary.RuntimeSessionID)
	if err != nil {
		return nil, err
	}
	return &media, nil
}

func (u *aiRuntimeControlUsecase) MintMediaSources(ctx context.Context, tenantID, streamSessionID string) (*domain.AIRuntimeMediaSourcesResponse, error) {
	session, err := u.activeSession(ctx, tenantID, streamSessionID)
	if err != nil {
		return nil, err
	}
	sources, err := u.mintMediaSourcesForSession(ctx, session)
	if err != nil {
		return nil, err
	}
	return &domain.AIRuntimeMediaSourcesResponse{Sources: sources}, nil
}

func (u *aiRuntimeControlUsecase) activeSession(ctx context.Context, tenantID, streamSessionID string) (*domain.AIRuntimeSession, error) {
	session, err := u.sessions.GetRuntimeSession(ctx, strings.TrimSpace(tenantID), strings.TrimSpace(streamSessionID))
	if err != nil {
		return nil, err
	}
	if session.Status != domain.AIRuntimeSessionStatusActive || session.RuntimeSessionID == "" {
		return nil, domain.ErrAIRuntimeInvalidTransition
	}
	return session, nil
}

func (u *aiRuntimeControlUsecase) runtime() AIRuntimeProviderClient {
	return u.provider
}

func (u *aiRuntimeControlUsecase) markStartFailed(ctx context.Context, tenantID, streamSessionID string, cause error) {
	_, updateErr := u.sessions.MarkRuntimeSessionStatus(
		context.WithoutCancel(ctx),
		tenantID,
		streamSessionID,
		domain.AIRuntimeSessionStatusFailed,
		sanitizeRuntimeError(cause),
		u.clock(),
	)
	if updateErr != nil {
		u.logger.Error("failed to mark AI runtime start failure",
			"stream_session_id", streamSessionID,
			"error", updateErr,
		)
	}
}

func (u *aiRuntimeControlUsecase) releaseRuntimeBudget(ctx context.Context, tenantID, requestID, reason string) {
	if u.budget == nil || strings.TrimSpace(requestID) == "" {
		return
	}
	u.budget.Release(context.WithoutCancel(ctx), tenantID, requestID, reason)
}

type runtimeMemberStartSpec struct {
	Cast          domain.AIRuntimeCastMember
	Avatar        *domain.AIRuntimeAvatar
	AvatarCatalog *domain.AvatarCatalog
}
