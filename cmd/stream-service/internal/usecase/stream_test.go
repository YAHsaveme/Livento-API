package usecase

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

type fixedClock struct {
	now time.Time
}

func (c fixedClock) Now() time.Time {
	return c.now
}

type recordingPublisher struct {
	events []domain.StreamLifecycleEvent
}

func (p *recordingPublisher) PublishSessionEvent(_ context.Context, event domain.StreamLifecycleEvent) error {
	p.events = append(p.events, event)
	return nil
}

type recordingEngine struct {
	terminated []string
	err        error
}

func (e *recordingEngine) TerminateSession(_ context.Context, _, sessionID string) error {
	e.terminated = append(e.terminated, sessionID)
	return e.err
}

type memoryRepo struct {
	sessions         map[string]*domain.StreamSession
	events           []*domain.StatusEvent
	replaceCastCalls int
}

func newMemoryRepo() *memoryRepo {
	return &memoryRepo{sessions: make(map[string]*domain.StreamSession)}
}

func (r *memoryRepo) CreateSession(_ context.Context, session *domain.StreamSession) error {
	if session.CreateIdempotencyKey != "" {
		for _, existing := range r.sessions {
			if existing.TenantID != session.TenantID || existing.CreateIdempotencyKey != session.CreateIdempotencyKey {
				continue
			}
			if existing.CreateRequestHash != session.CreateRequestHash {
				return domain.ErrIdempotencyConflict
			}
			*session = *cloneSession(existing)
			return domain.ErrIdempotencyReplay
		}
	}
	r.sessions[session.ID] = cloneSession(session)
	return nil
}

func (r *memoryRepo) DuplicateSession(ctx context.Context, _ string, session *domain.StreamSession) error {
	return r.CreateSession(ctx, session)
}

func (r *memoryRepo) GetSession(_ context.Context, tenantID, sessionID string) (*domain.StreamSession, error) {
	session, ok := r.sessions[sessionID]
	if !ok || session.TenantID != tenantID {
		return nil, domain.ErrSessionNotFound
	}
	return cloneSession(session), nil
}

func (r *memoryRepo) ListSessions(_ context.Context, filter domain.ListSessionsFilter) ([]*domain.StreamSession, error) {
	var sessions []*domain.StreamSession
	for _, session := range r.sessions {
		if session.TenantID != filter.TenantID {
			continue
		}
		if filter.Status != "" && session.Status != filter.Status {
			continue
		}
		sessions = append(sessions, cloneSession(session))
	}
	return sessions, nil
}

func (r *memoryRepo) UpdateSession(_ context.Context, session *domain.StreamSession) error {
	if _, ok := r.sessions[session.ID]; !ok {
		return domain.ErrSessionNotFound
	}
	r.sessions[session.ID] = cloneSession(session)
	return nil
}

func (r *memoryRepo) PatchSessionStudioLayout(_ context.Context, tenantID, sessionID, actorID string, layout any, at time.Time) (*domain.StreamSession, error) {
	session, ok := r.sessions[sessionID]
	if !ok || session.TenantID != tenantID {
		return nil, domain.ErrSessionNotFound
	}
	if !domain.SessionAllowsAssetChanges(session.Status) {
		return nil, domain.ErrInvalidStatusTransition
	}
	metadata := cloneMetadataForTest(session.Metadata)
	if layout == nil {
		delete(metadata, "studio_layout")
	} else {
		metadata["studio_layout"] = layout
	}
	session.Metadata, session.UpdatedBy, session.UpdatedAt = metadata, actorID, at
	return cloneSession(session), nil
}

func cloneMetadataForTest(in map[string]any) map[string]any {
	out := make(map[string]any, len(in)+1)
	for k, v := range in {
		out[k] = v
	}
	return out
}

func (r *memoryRepo) TransitionSession(_ context.Context, tenantID, sessionID string, allowedFrom []domain.StreamStatus, to domain.StreamStatus, patch domain.StatusPatch) (*domain.StreamSession, error) {
	session, ok := r.sessions[sessionID]
	if !ok || session.TenantID != tenantID {
		return nil, domain.ErrSessionNotFound
	}
	if !statusAllowedForTest(session.Status, allowedFrom) || !domain.CanTransition(session.Status, to) {
		return nil, domain.ErrInvalidStatusTransition
	}
	from := session.Status
	occurredAt := patch.OccurredAt
	if occurredAt.IsZero() {
		occurredAt = time.Now().UTC()
	}

	session.Status = to
	session.UpdatedAt = occurredAt
	if patch.ActorID != "" {
		session.UpdatedBy = patch.ActorID
	}
	if patch.ExternalSessionID != "" {
		session.ExternalSessionID = patch.ExternalSessionID
	}
	if patch.ActualStartAt != nil {
		start := patch.ActualStartAt.UTC()
		session.ActualStartAt = &start
	}
	if patch.ActualEndAt != nil {
		end := patch.ActualEndAt.UTC()
		session.ActualEndAt = &end
	}
	if patch.FailureReason != "" {
		session.FailureReason = patch.FailureReason
	}
	if patch.CancellationReason != "" {
		session.CancellationReason = patch.CancellationReason
	}

	r.events = append(r.events, &domain.StatusEvent{
		SessionID:  session.ID,
		TenantID:   session.TenantID,
		FromStatus: from,
		ToStatus:   to,
		Reason:     patch.Reason,
		ActorID:    patch.ActorID,
		Metadata:   patch.Metadata,
		OccurredAt: occurredAt,
	})
	return cloneSession(session), nil
}

func (r *memoryRepo) ClaimSessionsForPreparation(ctx context.Context, now time.Time, horizon time.Time, limit int) ([]*domain.StreamSession, error) {
	var claimed []*domain.StreamSession
	for _, session := range r.sessions {
		if len(claimed) >= limit {
			break
		}
		if session.Status == domain.StatusScheduled &&
			session.AutoStart &&
			!session.ScheduledStartAt.After(horizon) &&
			(session.ScheduledEndAt == nil || session.ScheduledEndAt.After(now)) {
			transitioned, err := r.TransitionSession(ctx, session.TenantID, session.ID, []domain.StreamStatus{domain.StatusScheduled}, domain.StatusPreparing, domain.StatusPatch{
				Reason:     reasonScheduledStartDue,
				OccurredAt: now,
				Metadata:   schedulerMetadata(nil),
			})
			if err != nil {
				return nil, err
			}
			claimed = append(claimed, transitioned)
		}
	}
	return claimed, nil
}

func (r *memoryRepo) ClaimSessionsForEnding(ctx context.Context, now time.Time, limit int) ([]*domain.StreamSession, error) {
	var claimed []*domain.StreamSession
	for _, session := range r.sessions {
		if len(claimed) >= limit {
			break
		}
		if (session.Status == domain.StatusLive || session.Status == domain.StatusPaused) &&
			session.ScheduledEndAt != nil &&
			!session.ScheduledEndAt.After(now) {
			transitioned, err := r.TransitionSession(ctx, session.TenantID, session.ID, []domain.StreamStatus{domain.StatusLive, domain.StatusPaused}, domain.StatusEnding, domain.StatusPatch{
				Reason:     reasonScheduledEndReached,
				OccurredAt: now,
				Metadata:   schedulerMetadata(nil),
			})
			if err != nil {
				return nil, err
			}
			claimed = append(claimed, transitioned)
		}
	}
	return claimed, nil
}

func (r *memoryRepo) ClaimStalePreparingSessions(ctx context.Context, now time.Time, cutoff time.Time, limit int) ([]*domain.StreamSession, error) {
	return r.claimStaleSessions(ctx, domain.StatusPreparing, now, cutoff, reasonPreparationTimeout, limit)
}

func (r *memoryRepo) ClaimStaleReadySessions(ctx context.Context, now time.Time, cutoff time.Time, limit int) ([]*domain.StreamSession, error) {
	return r.claimStaleSessions(ctx, domain.StatusReady, now, cutoff, reasonReadyTimeout, limit)
}

func (r *memoryRepo) ClaimStaleEndingSessions(ctx context.Context, now time.Time, cutoff time.Time, limit int) ([]*domain.StreamSession, error) {
	return r.claimStaleSessions(ctx, domain.StatusEnding, now, cutoff, reasonEndingTimeout, limit)
}

func (r *memoryRepo) claimStaleSessions(ctx context.Context, status domain.StreamStatus, now time.Time, cutoff time.Time, reason string, limit int) ([]*domain.StreamSession, error) {
	var claimed []*domain.StreamSession
	for _, session := range r.sessions {
		if len(claimed) >= limit {
			break
		}
		if session.Status != status || session.UpdatedAt.After(cutoff) {
			continue
		}

		transitioned, err := r.TransitionSession(ctx, session.TenantID, session.ID, []domain.StreamStatus{status}, domain.StatusFailed, domain.StatusPatch{
			Reason:        reason,
			FailureReason: reason,
			ActualEndAt:   &now,
			OccurredAt:    now,
			Metadata: schedulerMetadata(map[string]any{
				schedulerMetadataTimeoutStatus: status,
			}),
		})
		if err != nil {
			return nil, err
		}
		claimed = append(claimed, transitioned)
	}
	return claimed, nil
}

func (r *memoryRepo) ListSessionEvents(_ context.Context, tenantID, sessionID string, _ int) ([]*domain.StatusEvent, error) {
	var events []*domain.StatusEvent
	for _, event := range r.events {
		if event.TenantID == tenantID && event.SessionID == sessionID {
			events = append(events, event)
		}
	}
	return events, nil
}

func (r *memoryRepo) ReplaceSessionCast(_ context.Context, tenantID, sessionID, actorID string, members []domain.StreamCastMember, occurredAt time.Time) ([]domain.StreamCastMember, error) {
	session, ok := r.sessions[sessionID]
	if !ok || session.TenantID != tenantID {
		return nil, domain.ErrSessionNotFound
	}
	r.replaceCastCalls++
	previous := append([]domain.StreamCastMember(nil), session.Cast...)
	session.Cast = append([]domain.StreamCastMember(nil), members...)
	for _, member := range members {
		if member.Role == domain.StreamCastRolePrimary {
			session.AIHostID = member.AIHostID
			session.AIHostConfigID = member.AIHostConfigID
		}
	}
	session.UpdatedBy = actorID
	session.UpdatedAt = occurredAt
	return previous, nil
}

func (r *memoryRepo) ListSessionCast(_ context.Context, tenantID, sessionID string) ([]domain.StreamCastMember, error) {
	session, ok := r.sessions[sessionID]
	if !ok || session.TenantID != tenantID {
		return nil, domain.ErrSessionNotFound
	}
	return append([]domain.StreamCastMember(nil), session.Cast...), nil
}

func TestCreateSessionDefaultsToScheduledTikTok(t *testing.T) {
	now := time.Date(2026, 6, 14, 10, 0, 0, 0, time.UTC)
	repo := newMemoryRepo()
	publisher := &recordingPublisher{}
	uc := NewStreamUsecase(repo, publisher, nil, Options{Clock: fixedClock{now: now}})

	endAt := now.Add(2 * time.Hour)
	session, err := uc.CreateSession(context.Background(), "tenant-1", "user-1", domain.CreateSessionRequest{
		AIHostID:          "host-1",
		AIHostConfigID:    "config-1",
		Title:             "Launch live",
		PlatformAccountID: "tiktok-account-1",
		ScheduledStartAt:  now.Add(10 * time.Minute),
		ScheduledEndAt:    &endAt,
	})
	if err != nil {
		t.Fatalf("CreateSession returned error: %v", err)
	}
	if session.Status != domain.StatusScheduled {
		t.Fatalf("status = %s, want %s", session.Status, domain.StatusScheduled)
	}
	if session.Platform != domain.PlatformTikTok {
		t.Fatalf("platform = %s, want %s", session.Platform, domain.PlatformTikTok)
	}
	if session.PlatformConnectionID != "" {
		t.Fatalf("platform_connection_id = %q, want historical TikTok empty value", session.PlatformConnectionID)
	}
	if !session.AutoStart {
		t.Fatal("auto_start = false, want true")
	}
	if len(publisher.events) != 2 {
		t.Fatalf("published events = %d, want 2", len(publisher.events))
	}
}

func TestCreateFacebookSessionProvisionsVerifiedBindingWithoutReadiness(t *testing.T) {
	now := time.Date(2026, 9, 28, 10, 0, 0, 0, time.UTC)
	repo := newMemoryRepo()
	publisher := &recordingPublisher{}
	uc := NewStreamUsecase(repo, publisher, nil, Options{Clock: fixedClock{now: now}})
	endAt := now.Add(2 * time.Hour)
	req := domain.CreateSessionRequest{
		AIHostID:             "host-1",
		AIHostConfigID:       "config-1",
		Title:                "Facebook guided launch",
		Platform:             domain.PlatformFacebook,
		PlatformAccountID:    "facebook-page-1",
		PlatformConnectionID: "61f22b58-d3b3-4a64-a274-680dfddc0e11",
		ScheduledStartAt:     now.Add(time.Hour),
		ScheduledEndAt:       &endAt,
		IdempotencyKey:       "facebook-create-1",
		Metadata: map[string]any{
			"tenant_id":              "forged-tenant",
			"platform_connection_id": "forged-connection",
			"page_id":                "forged-page",
			"media_ready":            true,
			"custom_note":            "keep me",
		},
	}

	session, err := uc.CreateSession(context.Background(), "tenant-1", "owner-1", req)
	if err != nil {
		t.Fatalf("CreateSession returned error: %v", err)
	}
	if session.AutoStart {
		t.Fatal("Facebook session auto_start = true, want false during Phase A provisioning")
	}
	if session.PlatformConnectionID != req.PlatformConnectionID || session.PlatformAccountID != req.PlatformAccountID {
		t.Fatalf("Facebook binding = %q/%q, want %q/%q", session.PlatformConnectionID, session.PlatformAccountID, req.PlatformConnectionID, req.PlatformAccountID)
	}
	if session.Metadata["custom_note"] != "keep me" {
		t.Fatalf("metadata custom_note = %#v, want preserved value", session.Metadata["custom_note"])
	}
	for _, key := range []string{"tenant_id", "platform_connection_id", "page_id", "media_ready"} {
		if _, exists := session.Metadata[key]; exists {
			t.Fatalf("client-controlled %s survived Facebook canonicalization: %#v", key, session.Metadata)
		}
	}
	provisioning, ok := session.Metadata["facebook_provisioning"].(map[string]any)
	if !ok {
		t.Fatalf("facebook_provisioning metadata = %#v, want server-owned map", session.Metadata["facebook_provisioning"])
	}
	for _, key := range []string{"runtime_ready", "media_ready", "viewer_ready", "runnable"} {
		if provisioning[key] != nil {
			t.Fatalf("facebook provisioning %s = %#v, want omitted", key, provisioning[key])
		}
	}
	if _, err := uc.StartSession(context.Background(), session.TenantID, session.ID, "owner-1", domain.TransitionRequest{}); !errors.Is(err, domain.ErrPlatformBindingDenied) {
		t.Fatalf("StartSession error = %v, want unverified binding denied", err)
	}
	if len(publisher.events) != 2 || publisher.events[0].Payload["platform_connection_id"] != req.PlatformConnectionID {
		t.Fatalf("creation events = %#v, want authoritative Facebook connection audit payload", publisher.events)
	}

	replay, err := uc.CreateSession(context.Background(), "tenant-1", "owner-1", req)
	if err != nil {
		t.Fatalf("idempotent CreateSession replay returned error: %v", err)
	}
	if replay.ID != session.ID {
		t.Fatalf("idempotent replay session = %s, want %s", replay.ID, session.ID)
	}
	req.Title = "different request"
	if _, err := uc.CreateSession(context.Background(), "tenant-1", "owner-1", req); !errors.Is(err, domain.ErrIdempotencyConflict) {
		t.Fatalf("conflicting idempotent replay error = %v, want ErrIdempotencyConflict", err)
	}
}

func TestCreateFacebookSessionRejectsUnboundAndAutoStartRequests(t *testing.T) {
	now := time.Date(2026, 9, 28, 10, 0, 0, 0, time.UTC)
	uc := NewStreamUsecase(newMemoryRepo(), &recordingPublisher{}, nil, Options{Clock: fixedClock{now: now}})
	endAt := now.Add(time.Hour)
	base := domain.CreateSessionRequest{
		AIHostID:          "host-1",
		AIHostConfigID:    "config-1",
		Title:             "Facebook guided launch",
		Platform:          domain.PlatformFacebook,
		PlatformAccountID: "facebook-page-1",
		ScheduledStartAt:  now.Add(time.Hour),
		ScheduledEndAt:    &endAt,
	}
	if _, err := uc.CreateSession(context.Background(), "tenant-1", "owner-1", base); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("unbound Facebook create error = %v, want validation error", err)
	}
	base.PlatformConnectionID = "61f22b58-d3b3-4a64-a274-680dfddc0e11"
	base.AutoStart = boolPtr(true)
	if _, err := uc.CreateSession(context.Background(), "tenant-1", "owner-1", base); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("auto-start Facebook create error = %v, want validation error", err)
	}
}

func TestFacebookSessionCannotChangePageOrCreateAnUnboundDuplicate(t *testing.T) {
	now := time.Date(2026, 9, 28, 10, 0, 0, 0, time.UTC)
	repo := newMemoryRepo()
	uc := NewStreamUsecase(repo, &recordingPublisher{}, nil, Options{Clock: fixedClock{now: now}})
	endAt := now.Add(time.Hour)
	session := &domain.StreamSession{
		ID:                   "facebook-session-1",
		TenantID:             "tenant-1",
		AIHostID:             "host-1",
		AIHostConfigID:       "config-1",
		Title:                "Facebook guided launch",
		Platform:             domain.PlatformFacebook,
		PlatformAccountID:    "facebook-page-1",
		PlatformConnectionID: "61f22b58-d3b3-4a64-a274-680dfddc0e11",
		Status:               domain.StatusScheduled,
		ScheduledStartAt:     now.Add(time.Hour),
		ScheduledEndAt:       &endAt,
		CreatedAt:            now,
		UpdatedAt:            now,
	}
	repo.sessions[session.ID] = cloneSession(session)

	otherPage := "facebook-page-2"
	if _, err := uc.UpdateSession(context.Background(), session.TenantID, session.ID, "owner-1", domain.UpdateSessionRequest{PlatformAccountID: &otherPage}); !errors.Is(err, domain.ErrPlatformBindingDenied) {
		t.Fatalf("Facebook Page update error = %v, want ErrPlatformBindingDenied", err)
	}
	if _, err := uc.DuplicateSession(context.Background(), session.TenantID, session.ID, "owner-1", domain.DuplicateSessionRequest{}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("Facebook duplicate error = %v, want validation error", err)
	}
}

func TestFacebookSessionPatchCannotForgeServerOwnedMetadata(t *testing.T) {
	now := time.Date(2026, 9, 28, 10, 0, 0, 0, time.UTC)
	repo := newMemoryRepo()
	uc := NewStreamUsecase(repo, &recordingPublisher{}, nil, Options{Clock: fixedClock{now: now}})
	endAt := now.Add(2 * time.Hour)
	session, err := uc.CreateSession(context.Background(), "tenant-1", "owner-1", domain.CreateSessionRequest{
		AIHostID: "host-1", AIHostConfigID: "config-1", Title: "Facebook guided launch",
		Platform: domain.PlatformFacebook, PlatformAccountID: "facebook-page-1",
		PlatformConnectionID: "61f22b58-d3b3-4a64-a274-680dfddc0e11",
		ScheduledStartAt:     now.Add(time.Hour), ScheduledEndAt: &endAt,
	})
	if err != nil {
		t.Fatalf("CreateSession returned error: %v", err)
	}
	title := "Renamed"
	for name, req := range map[string]domain.UpdateSessionRequest{
		"forged metadata": {Metadata: map[string]any{
			"custom_note": "keep me",
			"tenant_id":   "tenant-2", "platform_connection_id": "forged", "page_id": "forged", "runnable": true,
			"facebook_provisioning": map[string]any{
				"connection_id": "forged", "page_id": "forged",
				"runtime_ready": true, "media_ready": true, "viewer_ready": true, "runnable": true,
			},
		}},
		"metadata cleared": {Metadata: map[string]any{}},
		"title only":       {Title: &title},
	} {
		updated, err := uc.UpdateSession(context.Background(), session.TenantID, session.ID, "owner-1", req)
		if err != nil {
			t.Fatalf("%s: UpdateSession returned error: %v", name, err)
		}
		for _, got := range []*domain.StreamSession{updated, repo.sessions[session.ID]} {
			for _, key := range []string{"tenant_id", "platform_connection_id", "page_id", "runnable"} {
				if _, exists := got.Metadata[key]; exists {
					t.Fatalf("%s: forged %s persisted: %#v", name, key, got.Metadata)
				}
			}
			provisioning, _ := got.Metadata["facebook_provisioning"].(map[string]any)
			if provisioning["connection_id"] != session.PlatformConnectionID || provisioning["page_id"] != session.PlatformAccountID {
				t.Fatalf("%s: provisioning binding = %#v, want canonical connection/Page", name, provisioning)
			}
			for _, key := range []string{"runtime_ready", "media_ready", "viewer_ready", "runnable"} {
				if provisioning[key] != nil {
					t.Fatalf("%s: provisioning %s = %#v, want omitted", name, key, provisioning[key])
				}
			}
		}
		if name == "forged metadata" && updated.Metadata["custom_note"] != "keep me" {
			t.Fatalf("editable metadata was not preserved: %#v", updated.Metadata)
		}
	}
}

func TestNonFacebookCreateRejectsPlatformConnectionID(t *testing.T) {
	now := time.Date(2026, 9, 28, 10, 0, 0, 0, time.UTC)
	repo := newMemoryRepo()
	uc := NewStreamUsecase(repo, &recordingPublisher{}, nil, Options{Clock: fixedClock{now: now}})
	for _, platform := range []string{"", domain.PlatformTikTok} {
		_, err := uc.CreateSession(context.Background(), "tenant-1", "owner-1", domain.CreateSessionRequest{
			AIHostID: "host-1", AIHostConfigID: "config-1", Title: "TikTok launch", Platform: platform,
			PlatformAccountID: "tiktok-account", PlatformConnectionID: "61f22b58-d3b3-4a64-a274-680dfddc0e11",
			ScheduledStartAt: now.Add(time.Hour),
		})
		if !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("platform %q with connection error = %v, want ErrValidation", platform, err)
		}
	}
	if len(repo.sessions) != 0 {
		t.Fatalf("rejected creates persisted %d sessions", len(repo.sessions))
	}
}

func boolPtr(value bool) *bool {
	return &value
}

func TestCreateSessionIdempotencyReplaysOriginalAndRejectsKeyReuse(t *testing.T) {
	now := time.Date(2026, 6, 14, 10, 0, 0, 0, time.UTC)
	repo := newMemoryRepo()
	publisher := &recordingPublisher{}
	uc := NewStreamUsecase(repo, publisher, nil, Options{Clock: fixedClock{now: now}})
	request := domain.CreateSessionRequest{
		AIHostID:          "host-1",
		AIHostConfigID:    "config-1",
		Title:             "Idempotent launch",
		PlatformAccountID: "account-1",
		Status:            domain.StatusDraft,
		ScheduledStartAt:  now.Add(time.Hour),
		IdempotencyKey:    "web-create-1",
	}

	first, err := uc.CreateSession(context.Background(), "tenant-1", "owner-1", request)
	if err != nil {
		t.Fatalf("first CreateSession returned error: %v", err)
	}
	replayed, err := uc.CreateSession(context.Background(), "tenant-1", "owner-1", request)
	if err != nil {
		t.Fatalf("replayed CreateSession returned error: %v", err)
	}
	if replayed.ID != first.ID || len(repo.sessions) != 1 {
		t.Fatalf("replay returned %s with %d sessions, want %s with one session", replayed.ID, len(repo.sessions), first.ID)
	}
	if len(publisher.events) != 1 {
		t.Fatalf("published events = %d, want one create event", len(publisher.events))
	}

	request.Title = "Different payload"
	if _, err := uc.CreateSession(context.Background(), "tenant-1", "owner-1", request); !errors.Is(err, domain.ErrIdempotencyConflict) {
		t.Fatalf("key reuse error = %v, want ErrIdempotencyConflict", err)
	}
}

func TestDuplicateSessionCreatesSafeEditableProjectCopy(t *testing.T) {
	now := time.Date(2026, 8, 14, 9, 0, 0, 0, time.UTC)
	repo := newMemoryRepo()
	publisher := &recordingPublisher{}
	uc := NewStreamUsecase(repo, publisher, nil, Options{Clock: fixedClock{now: now}})
	source := mustCreateSession(t, uc, now)
	source.Status = domain.StatusEnded
	source.Metadata = map[string]any{
		"broadcast_destination_ids": []any{"destination-1"},
		"studio_setup_completed":    true,
		"script":                    "Kịch bản đã lưu",
	}
	repo.sessions[source.ID] = cloneSession(source)

	copy, err := uc.DuplicateSession(context.Background(), source.TenantID, source.ID, "owner-2", domain.DuplicateSessionRequest{
		Title:          "Phiên tái sử dụng 24/7",
		IdempotencyKey: "duplicate-project-1",
	})
	if err != nil {
		t.Fatalf("DuplicateSession() error = %v", err)
	}
	if copy.ID == source.ID || copy.Status != domain.StatusDraft || copy.AutoStart {
		t.Fatalf("copy = %#v, want a distinct manual draft", copy)
	}
	if copy.Title != "Phiên tái sử dụng 24/7" || copy.Metadata["script"] != "Kịch bản đã lưu" {
		t.Fatalf("copy did not preserve editable project content: %#v", copy)
	}
	if _, ok := copy.Metadata["broadcast_destination_ids"]; ok {
		t.Fatal("copied project retained broadcast destinations")
	}
	if _, ok := copy.Metadata["studio_setup_completed"]; ok {
		t.Fatal("copied project retained completed setup state")
	}
	if copy.PlatformAccountID != "" {
		t.Fatalf("copied project retained platform account %q", copy.PlatformAccountID)
	}
	if copy.Metadata["source_project_id"] != source.ID || len(copy.Cast) != len(source.Cast) {
		t.Fatalf("copy provenance/cast mismatch: %#v", copy)
	}

	// A real retry happens later, so its generated schedule timestamp differs.
	// The same semantic request and idempotency key must still replay.
	laterUC := NewStreamUsecase(repo, publisher, nil, Options{Clock: fixedClock{now: now.Add(time.Minute)}})
	replayed, err := laterUC.DuplicateSession(context.Background(), source.TenantID, source.ID, "owner-2", domain.DuplicateSessionRequest{
		Title:          "Phiên tái sử dụng 24/7",
		IdempotencyKey: "duplicate-project-1",
	})
	if err != nil || replayed.ID != copy.ID {
		t.Fatalf("idempotent replay = (%#v, %v), want original copy", replayed, err)
	}
}

func TestCreateAndReplaceMultiKOLCast(t *testing.T) {
	now := time.Date(2026, 6, 14, 10, 0, 0, 0, time.UTC)
	repo := newMemoryRepo()
	uc := NewStreamUsecase(repo, &recordingPublisher{}, nil, Options{Clock: fixedClock{now: now}})

	session, err := uc.CreateSession(context.Background(), "tenant-1", "owner-1", domain.CreateSessionRequest{
		AIHostID:          "host-1",
		AIHostConfigID:    "config-1",
		Title:             "Multi KOL launch",
		PlatformAccountID: "account-1",
		Status:            domain.StatusDraft,
		ScheduledStartAt:  now.Add(time.Hour),
		Cast: []domain.StreamCastMemberInput{
			{AIHostID: "host-1", AIHostConfigID: "config-1", Role: domain.StreamCastRolePrimary, Position: 0},
			{AIHostID: "host-2", AIHostConfigID: "config-2", Role: domain.StreamCastRoleCohost, Position: 1},
		},
	})
	if err != nil {
		t.Fatalf("CreateSession returned error: %v", err)
	}
	if len(session.Cast) != 2 || session.Cast[1].AIHostID != "host-2" {
		t.Fatalf("cast = %#v, want two ordered members", session.Cast)
	}

	updated, err := uc.ReplaceSessionCast(context.Background(), "tenant-1", session.ID, "owner-1", domain.ReplaceSessionCastRequest{
		Members: []domain.StreamCastMemberInput{
			{AIHostID: "host-2", AIHostConfigID: "config-2", Role: domain.StreamCastRolePrimary, Position: 0},
			{AIHostID: "host-1", AIHostConfigID: "config-1", Role: domain.StreamCastRoleCohost, Position: 1},
		},
	})
	if err != nil {
		t.Fatalf("ReplaceSessionCast returned error: %v", err)
	}
	if updated.AIHostID != "host-2" || updated.AIHostConfigID != "config-2" {
		t.Fatalf("primary projection = %s/%s, want host-2/config-2", updated.AIHostID, updated.AIHostConfigID)
	}
	if _, err := uc.ReplaceSessionCast(context.Background(), "tenant-1", session.ID, "owner-1", domain.ReplaceSessionCastRequest{
		Members: []domain.StreamCastMemberInput{
			{AIHostID: "host-2", AIHostConfigID: "config-2", Role: domain.StreamCastRolePrimary, Position: 0},
			{AIHostID: "host-1", AIHostConfigID: "config-1", Role: domain.StreamCastRoleCohost, Position: 1},
		},
	}); err != nil {
		t.Fatalf("idempotent ReplaceSessionCast returned error: %v", err)
	}
	if repo.replaceCastCalls != 1 {
		t.Fatalf("replace cast writes = %d, want 1", repo.replaceCastCalls)
	}
}

func TestLifecycleStartLiveStopComplete(t *testing.T) {
	now := time.Date(2026, 6, 14, 10, 0, 0, 0, time.UTC)
	repo := newMemoryRepo()
	uc := NewStreamUsecase(repo, &recordingPublisher{}, nil, Options{Clock: fixedClock{now: now}})

	session := mustCreateSession(t, uc, now)
	session, err := uc.StartSession(context.Background(), session.TenantID, session.ID, "user-1", domain.TransitionRequest{})
	if err != nil {
		t.Fatalf("StartSession returned error: %v", err)
	}
	if session.Status != domain.StatusPreparing {
		t.Fatalf("status = %s, want preparing", session.Status)
	}

	session, err = uc.MarkReady(context.Background(), session.TenantID, session.ID, "connector", domain.TransitionRequest{})
	if err != nil {
		t.Fatalf("MarkReady returned error: %v", err)
	}
	if session.Status != domain.StatusReady {
		t.Fatalf("status = %s, want ready", session.Status)
	}

	session, err = uc.GoLive(context.Background(), session.TenantID, session.ID, "connector", domain.TransitionRequest{ExternalSessionID: "tt-live-1"})
	if err != nil {
		t.Fatalf("GoLive returned error: %v", err)
	}
	if session.Status != domain.StatusLive {
		t.Fatalf("status = %s, want live", session.Status)
	}
	if session.ActualStartAt == nil {
		t.Fatal("actual_start_at is nil, want timestamp")
	}
	if session.ExternalSessionID != "tt-live-1" {
		t.Fatalf("external_session_id = %s, want tt-live-1", session.ExternalSessionID)
	}

	session, err = uc.RequestStopSession(context.Background(), session.TenantID, session.ID, "user-1", domain.TransitionRequest{})
	if err != nil {
		t.Fatalf("RequestStopSession returned error: %v", err)
	}
	if session.Status != domain.StatusEnding {
		t.Fatalf("status = %s, want ending", session.Status)
	}

	session, err = uc.CompleteSession(context.Background(), session.TenantID, session.ID, "connector", domain.TransitionRequest{})
	if err != nil {
		t.Fatalf("CompleteSession returned error: %v", err)
	}
	if session.Status != domain.StatusEnded {
		t.Fatalf("status = %s, want ended", session.Status)
	}
	if session.ActualEndAt == nil {
		t.Fatal("actual_end_at is nil, want timestamp")
	}

	_, err = uc.PauseSession(context.Background(), session.TenantID, session.ID, "user-1", domain.TransitionRequest{})
	if !errors.Is(err, domain.ErrInvalidStatusTransition) {
		t.Fatalf("PauseSession error = %v, want invalid transition", err)
	}
}

func TestEmergencyStopTerminatesRuntimeAndWritesAuditMetadata(t *testing.T) {
	now := time.Date(2026, 6, 14, 10, 0, 0, 0, time.UTC)
	repo := newMemoryRepo()
	publisher := &recordingPublisher{}
	engine := &recordingEngine{}
	uc := NewStreamUsecase(repo, publisher, engine, Options{Clock: fixedClock{now: now}})

	session := mustCreateSession(t, uc, now)
	session, err := uc.StartSession(context.Background(), session.TenantID, session.ID, "user-1", domain.TransitionRequest{})
	if err != nil {
		t.Fatalf("StartSession returned error: %v", err)
	}
	session, err = uc.GoLive(context.Background(), session.TenantID, session.ID, "connector", domain.TransitionRequest{ExternalSessionID: "tt-live-1"})
	if err != nil {
		t.Fatalf("GoLive returned error: %v", err)
	}

	session, err = uc.EmergencyStop(context.Background(), session.TenantID, session.ID, "admin-1", domain.EmergencyStopSessionRequest{
		Reason:         "policy violation",
		Severity:       domain.EmergencyStopSeverityHigh,
		Source:         "moderation_console",
		CorrelationID:  "incident-123",
		IdempotencyKey: "stop-123",
		Metadata: map[string]any{
			"moderation_case_id": "case-123",
		},
	})
	if err != nil {
		t.Fatalf("EmergencyStop returned error: %v", err)
	}
	if session.Status != domain.StatusFailed {
		t.Fatalf("status = %s, want failed", session.Status)
	}
	if session.FailureReason != "emergency_stop" {
		t.Fatalf("failure_reason = %s, want emergency_stop", session.FailureReason)
	}
	if session.ActualEndAt == nil {
		t.Fatal("actual_end_at is nil, want timestamp")
	}
	if len(engine.terminated) != 1 || engine.terminated[0] != session.ID {
		t.Fatalf("terminated = %v, want [%s]", engine.terminated, session.ID)
	}
	if len(repo.events) == 0 {
		t.Fatal("no status events were recorded")
	}
	lastEvent := repo.events[len(repo.events)-1]
	if lastEvent.ToStatus != domain.StatusFailed || lastEvent.Reason != "policy violation" {
		t.Fatalf("last event = %+v, want emergency failure event", lastEvent)
	}
	audit, ok := lastEvent.Metadata["emergency_stop"].(map[string]any)
	if !ok {
		t.Fatalf("emergency_stop metadata = %#v, want map", lastEvent.Metadata["emergency_stop"])
	}
	if audit["severity"] != domain.EmergencyStopSeverityHigh {
		t.Fatalf("severity = %v, want %s", audit["severity"], domain.EmergencyStopSeverityHigh)
	}
	if audit["source"] != "moderation_console" {
		t.Fatalf("source = %v, want moderation_console", audit["source"])
	}
	if audit["runtime_status"] != runtimeTerminationSucceeded {
		t.Fatalf("runtime_status = %v, want %s", audit["runtime_status"], runtimeTerminationSucceeded)
	}
	if audit["correlation_id"] != "incident-123" {
		t.Fatalf("correlation_id = %v, want incident-123", audit["correlation_id"])
	}
	if lastEvent.Metadata["moderation_case_id"] != "case-123" {
		t.Fatalf("moderation_case_id = %v, want case-123", lastEvent.Metadata["moderation_case_id"])
	}
}

func TestEmergencyStopFailsSessionWhenRuntimeTerminationFails(t *testing.T) {
	now := time.Date(2026, 6, 14, 10, 0, 0, 0, time.UTC)
	repo := newMemoryRepo()
	engine := &recordingEngine{err: errors.New("livekit unavailable")}
	uc := NewStreamUsecase(repo, &recordingPublisher{}, engine, Options{Clock: fixedClock{now: now}})

	session := mustCreateSession(t, uc, now)
	session, err := uc.StartSession(context.Background(), session.TenantID, session.ID, "user-1", domain.TransitionRequest{})
	if err != nil {
		t.Fatalf("StartSession returned error: %v", err)
	}

	session, err = uc.EmergencyStop(context.Background(), session.TenantID, session.ID, "admin-1", domain.EmergencyStopSessionRequest{
		Reason: "unsafe content",
	})
	if err != nil {
		t.Fatalf("EmergencyStop returned error: %v", err)
	}
	if session.Status != domain.StatusFailed {
		t.Fatalf("status = %s, want failed", session.Status)
	}
	lastEvent := repo.events[len(repo.events)-1]
	audit := lastEvent.Metadata["emergency_stop"].(map[string]any)
	if audit["runtime_status"] != runtimeTerminationFailed {
		t.Fatalf("runtime_status = %v, want %s", audit["runtime_status"], runtimeTerminationFailed)
	}
	if !strings.Contains(audit["runtime_error"].(string), "provider_unavailable") {
		t.Fatalf("runtime_error = %v, want the stable class provider_unavailable", audit["runtime_error"])
	}
}

func TestEmergencyStopIsIdempotentForAlreadyEmergencyStoppedSession(t *testing.T) {
	now := time.Date(2026, 6, 14, 10, 0, 0, 0, time.UTC)
	repo := newMemoryRepo()
	engine := &recordingEngine{}
	uc := NewStreamUsecase(repo, &recordingPublisher{}, engine, Options{Clock: fixedClock{now: now}})

	session := mustCreateSession(t, uc, now)
	session, err := uc.StartSession(context.Background(), session.TenantID, session.ID, "user-1", domain.TransitionRequest{})
	if err != nil {
		t.Fatalf("StartSession returned error: %v", err)
	}
	session, err = uc.EmergencyStop(context.Background(), session.TenantID, session.ID, "admin-1", domain.EmergencyStopSessionRequest{
		Reason: "policy violation",
	})
	if err != nil {
		t.Fatalf("EmergencyStop returned error: %v", err)
	}

	session, err = uc.EmergencyStop(context.Background(), session.TenantID, session.ID, "admin-1", domain.EmergencyStopSessionRequest{
		Reason: "policy violation",
	})
	if err != nil {
		t.Fatalf("second EmergencyStop returned error: %v", err)
	}
	if session.Status != domain.StatusFailed || session.FailureReason != "emergency_stop" {
		t.Fatalf("session = %+v, want already emergency stopped session", session)
	}
	if len(engine.terminated) != 2 {
		t.Fatalf("terminated calls = %d, want 2 so retry can clean up runtime", len(engine.terminated))
	}
}

func TestEmergencyStopPreventsScheduledSessionFromAutostarting(t *testing.T) {
	now := time.Date(2026, 6, 14, 10, 0, 0, 0, time.UTC)
	repo := newMemoryRepo()
	uc := NewStreamUsecase(repo, &recordingPublisher{}, nil, Options{Clock: fixedClock{now: now}})

	session := mustCreateSession(t, uc, now)
	session, err := uc.EmergencyStop(context.Background(), session.TenantID, session.ID, "admin-1", domain.EmergencyStopSessionRequest{
		Reason: "unsafe scheduled campaign",
	})
	if err != nil {
		t.Fatalf("EmergencyStop returned error: %v", err)
	}
	if session.Status != domain.StatusFailed {
		t.Fatalf("status = %s, want failed", session.Status)
	}

	claimed, err := uc.PrepareDueSessions(context.Background(), 2*time.Minute, 10)
	if err != nil {
		t.Fatalf("PrepareDueSessions returned error: %v", err)
	}
	if len(claimed) != 0 {
		t.Fatalf("claimed = %d, want 0", len(claimed))
	}
}

func TestPrepareDueSessionsClaimsOnlyDueAutoStartSessions(t *testing.T) {
	now := time.Date(2026, 6, 14, 10, 0, 0, 0, time.UTC)
	repo := newMemoryRepo()
	publisher := &recordingPublisher{}
	uc := NewStreamUsecase(repo, publisher, nil, Options{Clock: fixedClock{now: now}})

	due := mustCreateSession(t, uc, now)
	later := mustCreateSession(t, uc, now)
	later.ScheduledStartAt = now.Add(20 * time.Minute)
	if err := repo.UpdateSession(context.Background(), later); err != nil {
		t.Fatalf("UpdateSession returned error: %v", err)
	}

	claimed, err := uc.PrepareDueSessions(context.Background(), 2*time.Minute, 10)
	if err != nil {
		t.Fatalf("PrepareDueSessions returned error: %v", err)
	}
	if len(claimed) != 1 {
		t.Fatalf("claimed = %d, want 1", len(claimed))
	}
	if claimed[0].ID != due.ID {
		t.Fatalf("claimed session = %s, want %s", claimed[0].ID, due.ID)
	}
	if claimed[0].Status != domain.StatusPreparing {
		t.Fatalf("claimed status = %s, want preparing", claimed[0].Status)
	}
}

func TestPrepareDueSessionsSkipsExpiredScheduledSessions(t *testing.T) {
	now := time.Date(2026, 6, 14, 10, 0, 0, 0, time.UTC)
	repo := newMemoryRepo()
	uc := NewStreamUsecase(repo, &recordingPublisher{}, nil, Options{Clock: fixedClock{now: now}})

	expired := mustCreateSession(t, uc, now)
	expiredEnd := now.Add(-time.Minute)
	expired.ScheduledEndAt = &expiredEnd
	if err := repo.UpdateSession(context.Background(), expired); err != nil {
		t.Fatalf("UpdateSession returned error: %v", err)
	}

	claimed, err := uc.PrepareDueSessions(context.Background(), 2*time.Minute, 10)
	if err != nil {
		t.Fatalf("PrepareDueSessions returned error: %v", err)
	}
	if len(claimed) != 0 {
		t.Fatalf("claimed = %d, want 0", len(claimed))
	}
}

func TestRequestOverdueStopsClaimsLiveAndPausedSessions(t *testing.T) {
	now := time.Date(2026, 6, 14, 10, 0, 0, 0, time.UTC)
	repo := newMemoryRepo()
	uc := NewStreamUsecase(repo, &recordingPublisher{}, nil, Options{Clock: fixedClock{now: now}})

	live := mustCreateSession(t, uc, now)
	live, err := uc.StartSession(context.Background(), live.TenantID, live.ID, "user-1", domain.TransitionRequest{})
	if err != nil {
		t.Fatalf("StartSession returned error: %v", err)
	}
	live, err = uc.GoLive(context.Background(), live.TenantID, live.ID, "connector", domain.TransitionRequest{ExternalSessionID: "tt-live-1"})
	if err != nil {
		t.Fatalf("GoLive returned error: %v", err)
	}
	liveEnd := now.Add(-time.Minute)
	live.ScheduledEndAt = &liveEnd
	if err := repo.UpdateSession(context.Background(), live); err != nil {
		t.Fatalf("UpdateSession returned error: %v", err)
	}

	paused := mustCreateSession(t, uc, now)
	paused, err = uc.StartSession(context.Background(), paused.TenantID, paused.ID, "user-1", domain.TransitionRequest{})
	if err != nil {
		t.Fatalf("StartSession returned error: %v", err)
	}
	paused, err = uc.GoLive(context.Background(), paused.TenantID, paused.ID, "connector", domain.TransitionRequest{ExternalSessionID: "tt-live-2"})
	if err != nil {
		t.Fatalf("GoLive returned error: %v", err)
	}
	paused, err = uc.PauseSession(context.Background(), paused.TenantID, paused.ID, "user-1", domain.TransitionRequest{})
	if err != nil {
		t.Fatalf("PauseSession returned error: %v", err)
	}
	pausedEnd := now.Add(-2 * time.Minute)
	paused.ScheduledEndAt = &pausedEnd
	if err := repo.UpdateSession(context.Background(), paused); err != nil {
		t.Fatalf("UpdateSession returned error: %v", err)
	}

	claimed, err := uc.RequestOverdueStops(context.Background(), 10)
	if err != nil {
		t.Fatalf("RequestOverdueStops returned error: %v", err)
	}
	if len(claimed) != 2 {
		t.Fatalf("claimed = %d, want 2", len(claimed))
	}
	for _, session := range claimed {
		if session.Status != domain.StatusEnding {
			t.Fatalf("claimed status = %s, want ending", session.Status)
		}
	}
}

func TestFailStalePreparingSessionsFailsAndTerminatesRuntime(t *testing.T) {
	now := time.Date(2026, 6, 14, 10, 0, 0, 0, time.UTC)
	repo := newMemoryRepo()
	publisher := &recordingPublisher{}
	engine := &recordingEngine{}
	uc := NewStreamUsecase(repo, publisher, engine, Options{Clock: fixedClock{now: now}})

	session := mustCreateSession(t, uc, now)
	session, err := uc.StartSession(context.Background(), session.TenantID, session.ID, "user-1", domain.TransitionRequest{})
	if err != nil {
		t.Fatalf("StartSession returned error: %v", err)
	}
	repo.sessions[session.ID].UpdatedAt = now.Add(-11 * time.Minute)

	claimed, err := uc.FailStalePreparingSessions(context.Background(), 10*time.Minute, 10)
	if err != nil {
		t.Fatalf("FailStalePreparingSessions returned error: %v", err)
	}
	if len(claimed) != 1 {
		t.Fatalf("claimed = %d, want 1", len(claimed))
	}
	if claimed[0].Status != domain.StatusFailed {
		t.Fatalf("status = %s, want failed", claimed[0].Status)
	}
	if claimed[0].FailureReason != reasonPreparationTimeout {
		t.Fatalf("failure_reason = %s, want %s", claimed[0].FailureReason, reasonPreparationTimeout)
	}
	if claimed[0].ActualEndAt == nil {
		t.Fatal("actual_end_at is nil, want timestamp")
	}
	if len(engine.terminated) != 1 || engine.terminated[0] != session.ID {
		t.Fatalf("terminated = %v, want [%s]", engine.terminated, session.ID)
	}
	if publisher.events[len(publisher.events)-1].EventType != domain.EventSessionFailed {
		t.Fatalf("last event = %s, want %s", publisher.events[len(publisher.events)-1].EventType, domain.EventSessionFailed)
	}
}

func TestFailStalePreparingSessionsIgnoresFreshSessions(t *testing.T) {
	now := time.Date(2026, 6, 14, 10, 0, 0, 0, time.UTC)
	repo := newMemoryRepo()
	engine := &recordingEngine{}
	uc := NewStreamUsecase(repo, &recordingPublisher{}, engine, Options{Clock: fixedClock{now: now}})

	session := mustCreateSession(t, uc, now)
	if _, err := uc.StartSession(context.Background(), session.TenantID, session.ID, "user-1", domain.TransitionRequest{}); err != nil {
		t.Fatalf("StartSession returned error: %v", err)
	}

	claimed, err := uc.FailStalePreparingSessions(context.Background(), 10*time.Minute, 10)
	if err != nil {
		t.Fatalf("FailStalePreparingSessions returned error: %v", err)
	}
	if len(claimed) != 0 {
		t.Fatalf("claimed = %d, want 0", len(claimed))
	}
	if len(engine.terminated) != 0 {
		t.Fatalf("terminated = %v, want none", engine.terminated)
	}
}

func TestFailStaleReadySessionsFailsAndTerminatesRuntime(t *testing.T) {
	now := time.Date(2026, 6, 14, 10, 0, 0, 0, time.UTC)
	repo := newMemoryRepo()
	publisher := &recordingPublisher{}
	engine := &recordingEngine{}
	uc := NewStreamUsecase(repo, publisher, engine, Options{Clock: fixedClock{now: now}})

	session := mustCreateSession(t, uc, now)
	if _, err := uc.StartSession(context.Background(), session.TenantID, session.ID, "user-1", domain.TransitionRequest{}); err != nil {
		t.Fatalf("StartSession returned error: %v", err)
	}
	repo.sessions[session.ID].Status = domain.StatusReady
	repo.sessions[session.ID].UpdatedAt = now.Add(-21 * time.Minute)

	claimed, err := uc.FailStaleReadySessions(context.Background(), 20*time.Minute, 10)
	if err != nil {
		t.Fatalf("FailStaleReadySessions returned error: %v", err)
	}
	if len(claimed) != 1 || claimed[0].Status != domain.StatusFailed || claimed[0].FailureReason != reasonReadyTimeout {
		t.Fatalf("claimed = %+v, want one failed session with %s", claimed, reasonReadyTimeout)
	}
	if len(engine.terminated) != 1 || engine.terminated[0] != session.ID {
		t.Fatalf("terminated = %v, want [%s]", engine.terminated, session.ID)
	}
}

func TestFailStaleReadySessionsIgnoresFreshAndDisabled(t *testing.T) {
	now := time.Date(2026, 6, 14, 10, 0, 0, 0, time.UTC)
	repo := newMemoryRepo()
	engine := &recordingEngine{}
	uc := NewStreamUsecase(repo, &recordingPublisher{}, engine, Options{Clock: fixedClock{now: now}})

	session := mustCreateSession(t, uc, now)
	if _, err := uc.StartSession(context.Background(), session.TenantID, session.ID, "user-1", domain.TransitionRequest{}); err != nil {
		t.Fatalf("StartSession returned error: %v", err)
	}
	repo.sessions[session.ID].Status = domain.StatusReady
	repo.sessions[session.ID].UpdatedAt = now.Add(-5 * time.Minute)

	for name, timeout := range map[string]time.Duration{"fresh": 20 * time.Minute, "disabled": 0} {
		claimed, err := uc.FailStaleReadySessions(context.Background(), timeout, 10)
		if err != nil || len(claimed) != 0 {
			t.Fatalf("%s: claimed = %v err = %v, want none", name, claimed, err)
		}
	}
	if len(engine.terminated) != 0 {
		t.Fatalf("terminated = %v, want none", engine.terminated)
	}
}

func TestFailStaleEndingSessionsFailsAndTerminatesRuntime(t *testing.T) {
	now := time.Date(2026, 6, 14, 10, 0, 0, 0, time.UTC)
	repo := newMemoryRepo()
	engine := &recordingEngine{}
	uc := NewStreamUsecase(repo, &recordingPublisher{}, engine, Options{Clock: fixedClock{now: now}})

	session := mustCreateSession(t, uc, now)
	session, err := uc.StartSession(context.Background(), session.TenantID, session.ID, "user-1", domain.TransitionRequest{})
	if err != nil {
		t.Fatalf("StartSession returned error: %v", err)
	}
	session, err = uc.GoLive(context.Background(), session.TenantID, session.ID, "connector", domain.TransitionRequest{ExternalSessionID: "tt-live-1"})
	if err != nil {
		t.Fatalf("GoLive returned error: %v", err)
	}
	session, err = uc.RequestStopSession(context.Background(), session.TenantID, session.ID, "user-1", domain.TransitionRequest{})
	if err != nil {
		t.Fatalf("RequestStopSession returned error: %v", err)
	}
	repo.sessions[session.ID].UpdatedAt = now.Add(-6 * time.Minute)

	claimed, err := uc.FailStaleEndingSessions(context.Background(), 5*time.Minute, 10)
	if err != nil {
		t.Fatalf("FailStaleEndingSessions returned error: %v", err)
	}
	if len(claimed) != 1 {
		t.Fatalf("claimed = %d, want 1", len(claimed))
	}
	if claimed[0].Status != domain.StatusFailed {
		t.Fatalf("status = %s, want failed", claimed[0].Status)
	}
	if claimed[0].FailureReason != reasonEndingTimeout {
		t.Fatalf("failure_reason = %s, want %s", claimed[0].FailureReason, reasonEndingTimeout)
	}
	if len(engine.terminated) != 1 || engine.terminated[0] != session.ID {
		t.Fatalf("terminated = %v, want [%s]", engine.terminated, session.ID)
	}
}

func mustCreateSession(t *testing.T, uc domain.StreamUsecase, now time.Time) *domain.StreamSession {
	t.Helper()
	endAt := now.Add(2 * time.Hour)
	session, err := uc.CreateSession(context.Background(), "tenant-1", "user-1", domain.CreateSessionRequest{
		AIHostID:          "host-1",
		AIHostConfigID:    "config-1",
		Title:             "Launch live",
		PlatformAccountID: "tiktok-account-1",
		ScheduledStartAt:  now.Add(time.Minute),
		ScheduledEndAt:    &endAt,
	})
	if err != nil {
		t.Fatalf("CreateSession returned error: %v", err)
	}
	return session
}

func cloneSession(session *domain.StreamSession) *domain.StreamSession {
	if session == nil {
		return nil
	}
	clone := *session
	if session.ScheduledEndAt != nil {
		value := *session.ScheduledEndAt
		clone.ScheduledEndAt = &value
	}
	if session.ActualStartAt != nil {
		value := *session.ActualStartAt
		clone.ActualStartAt = &value
	}
	if session.ActualEndAt != nil {
		value := *session.ActualEndAt
		clone.ActualEndAt = &value
	}
	if session.Metadata != nil {
		clone.Metadata = make(map[string]any, len(session.Metadata))
		for key, value := range session.Metadata {
			clone.Metadata[key] = value
		}
	}
	clone.Cast = append([]domain.StreamCastMember(nil), session.Cast...)
	return &clone
}

func statusAllowedForTest(status domain.StreamStatus, allowed []domain.StreamStatus) bool {
	if len(allowed) == 0 {
		return true
	}
	for _, candidate := range allowed {
		if status == candidate {
			return true
		}
	}
	return false
}

func TestCastMemberCarriesAvatarAndVoiceAndRejectsBadValues(t *testing.T) {
	now := time.Date(2026, 6, 14, 10, 0, 0, 0, time.UTC)
	repo := newMemoryRepo()
	uc := NewStreamUsecase(repo, &recordingPublisher{}, nil, Options{Clock: fixedClock{now: now}})
	base := domain.CreateSessionRequest{
		AIHostID: "host-1", AIHostConfigID: "config-1", Title: "Avatar per session", PlatformAccountID: "account-1",
		Status: domain.StatusDraft, ScheduledStartAt: now.Add(time.Hour),
	}
	const avatar = "11111111-1111-4111-8111-111111111111"
	member := func(avatarID, voice string) []domain.StreamCastMemberInput {
		return []domain.StreamCastMemberInput{{AIHostID: "host-1", AIHostConfigID: "config-1", AvatarCatalogID: avatarID, VoiceID: voice, Position: 0}}
	}

	good := base
	good.Cast = member(" "+avatar+" ", " Trúc Ly ")
	session, err := uc.CreateSession(context.Background(), "tenant-1", "owner-1", good)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if got := session.Cast[0]; got.AvatarCatalogID != avatar || got.VoiceID != "Trúc Ly" {
		t.Fatalf("cast member = %#v, want trimmed avatar and voice", got)
	}

	// changing only the avatar or voice is a real change, not an idempotent no-op
	if _, err := uc.ReplaceSessionCast(context.Background(), "tenant-1", session.ID, "owner-1", domain.ReplaceSessionCastRequest{Members: member(avatar, "Hải Đăng")}); err != nil {
		t.Fatal(err)
	}
	if repo.replaceCastCalls != 1 {
		t.Fatalf("a voice-only change must be written, replace calls = %d", repo.replaceCastCalls)
	}

	for name, input := range map[string][]domain.StreamCastMemberInput{
		"avatar not a uuid": member("not-a-uuid", ""),
		"voice too long":    member(avatar, strings.Repeat("v", 129)),
		"voice with a tab":  member(avatar, "a\tb"),
	} {
		bad := base
		bad.Cast = input
		if _, err := uc.CreateSession(context.Background(), "tenant-1", "owner-1", bad); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("%s: err = %v, want a validation error", name, err)
		}
	}
}

func TestCreateIdempotencyConflictsWhenOnlyTheAvatarOrVoiceDiffers(t *testing.T) {
	now := time.Date(2026, 6, 14, 10, 0, 0, 0, time.UTC)
	repo := newMemoryRepo()
	uc := NewStreamUsecase(repo, &recordingPublisher{}, nil, Options{Clock: fixedClock{now: now}})
	const avatarA = "11111111-1111-4111-8111-111111111111"
	const avatarB = "22222222-2222-4222-8222-222222222222"
	request := func(avatar, voice string) domain.CreateSessionRequest {
		return domain.CreateSessionRequest{
			AIHostID: "host-1", AIHostConfigID: "config-1", Title: "Idem", PlatformAccountID: "account-1",
			Status: domain.StatusDraft, ScheduledStartAt: now.Add(time.Hour), IdempotencyKey: "key-1",
			Cast: []domain.StreamCastMemberInput{{AIHostID: "host-1", AIHostConfigID: "config-1", AvatarCatalogID: avatar, VoiceID: voice, Position: 0}},
		}
	}
	if _, err := uc.CreateSession(context.Background(), "tenant-1", "owner-1", request(avatarA, "Trúc Ly")); err != nil {
		t.Fatalf("first create: %v", err)
	}
	if _, err := uc.CreateSession(context.Background(), "tenant-1", "owner-1", request(avatarA, "Trúc Ly")); err != nil {
		t.Fatalf("an identical retry must replay: %v", err)
	}
	for name, req := range map[string]domain.CreateSessionRequest{
		"different avatar": request(avatarB, "Trúc Ly"),
		"different voice":  request(avatarA, "Hải Đăng"),
	} {
		if _, err := uc.CreateSession(context.Background(), "tenant-1", "owner-1", req); !errors.Is(err, domain.ErrIdempotencyConflict) {
			t.Errorf("%s with the same key: err = %v, want an idempotency conflict", name, err)
		}
	}
}

func TestDuplicateSessionKeepsTheAvatarAndVoiceOfEveryCastMember(t *testing.T) {
	now := time.Date(2026, 6, 14, 10, 0, 0, 0, time.UTC)
	repo := newMemoryRepo()
	uc := NewStreamUsecase(repo, &recordingPublisher{}, nil, Options{Clock: fixedClock{now: now}})
	const avatar = "11111111-1111-4111-8111-111111111111"
	source, err := uc.CreateSession(context.Background(), "tenant-1", "owner-1", domain.CreateSessionRequest{
		AIHostID: "host-1", AIHostConfigID: "config-1", Title: "Source", PlatformAccountID: "account-1",
		Status: domain.StatusDraft, ScheduledStartAt: now.Add(time.Hour),
		Cast: []domain.StreamCastMemberInput{{AIHostID: "host-1", AIHostConfigID: "config-1", AvatarCatalogID: avatar, VoiceID: "Trúc Ly", Position: 0}},
	})
	if err != nil {
		t.Fatal(err)
	}
	copied, err := uc.DuplicateSession(context.Background(), "tenant-1", source.ID, "owner-1", domain.DuplicateSessionRequest{})
	if err != nil {
		t.Fatalf("DuplicateSession: %v", err)
	}
	if len(copied.Cast) != 1 || copied.Cast[0].AvatarCatalogID != avatar || copied.Cast[0].VoiceID != "Trúc Ly" {
		t.Fatalf("duplicate cast = %#v, want the source avatar and voice", copied.Cast)
	}
}
