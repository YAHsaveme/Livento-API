package usecase

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/eventbus"
)

type fakeLiveInputRuntime struct {
	calls             int
	failuresRemaining int
	alwaysFail        bool
	aiSessionID       string
	req               domain.LiveChatInputRequest
}

func (r *fakeLiveInputRuntime) SubmitLiveInput(ctx context.Context, aiSessionID string, req domain.LiveChatInputRequest) (domain.LiveChatInputResponse, error) {
	r.calls++
	r.aiSessionID = aiSessionID
	r.req = req
	if r.alwaysFail {
		return domain.LiveChatInputResponse{}, errors.New("runtime unavailable")
	}
	if r.failuresRemaining > 0 {
		r.failuresRemaining--
		return domain.LiveChatInputResponse{}, errors.New("runtime unavailable")
	}
	return domain.LiveChatInputResponse{
		RequestID: req.RequestID,
		Status:    "accepted",
		AIJobID:   "ai-job-1",
	}, nil
}

type fakeAIRequestStore struct {
	claim            *domain.AIRequestClaim
	claimErr         error
	completeErr      error
	failErr          error
	claimedRecord    *domain.AIRequestRecord
	lockUntil        time.Time
	completeCalls    int
	completedTenant  string
	completedKey     string
	completedAttempt int
	completedPatch   domain.AIRequestCompletion
	failCalls        int
	failedTenant     string
	failedKey        string
	failedAttempt    int
	failedPatch      domain.AIRequestFailure
	releaseCalls     int
	releaseErr       error
	releasedTenant   string
	releasedKey      string
	releasedAttempt  int
}

type fakeLiveChatContextBuilder struct {
	contextPayload *domain.AIContextEnvelope
	err            error
	calls          int
	requestID      string
	idempotencyKey string
}

func (b *fakeLiveChatContextBuilder) BuildLiveChatContext(
	_ context.Context,
	_ eventbus.Event,
	_ domain.NormalizedChatMessage,
	requestID string,
	idempotencyKey string,
) (*domain.AIContextEnvelope, error) {
	b.calls++
	b.requestID = requestID
	b.idempotencyKey = idempotencyKey
	if b.err != nil {
		return nil, b.err
	}
	return b.contextPayload, nil
}

func (s *fakeAIRequestStore) ClaimAIRequest(_ context.Context, record *domain.AIRequestRecord, lockUntil time.Time) (*domain.AIRequestClaim, error) {
	s.claimedRecord = record
	s.lockUntil = lockUntil
	if s.claimErr != nil {
		return nil, s.claimErr
	}
	if s.claim != nil {
		return s.claim, nil
	}
	return &domain.AIRequestClaim{Record: record, Acquired: true}, nil
}

func (s *fakeAIRequestStore) CompleteAIRequest(_ context.Context, tenantID, idempotencyKey string, attemptCount int, patch domain.AIRequestCompletion) (*domain.AIRequestRecord, error) {
	s.completeCalls++
	s.completedTenant = tenantID
	s.completedKey = idempotencyKey
	s.completedAttempt = attemptCount
	s.completedPatch = patch
	if s.completeErr != nil {
		return nil, s.completeErr
	}
	return &domain.AIRequestRecord{
		TenantID:        tenantID,
		IdempotencyKey:  idempotencyKey,
		Status:          domain.AIRequestStatusCompleted,
		AIJobID:         patch.AIJobID,
		ResponsePayload: patch.ResponsePayload,
		CompletedAt:     &patch.CompletedAt,
	}, nil
}

func (s *fakeAIRequestStore) FailAIRequest(_ context.Context, tenantID, idempotencyKey string, attemptCount int, patch domain.AIRequestFailure) (*domain.AIRequestRecord, error) {
	s.failCalls++
	s.failedTenant = tenantID
	s.failedKey = idempotencyKey
	s.failedAttempt = attemptCount
	s.failedPatch = patch
	if s.failErr != nil {
		return nil, s.failErr
	}
	status := patch.Status
	if status == "" {
		status = domain.AIRequestStatusFailed
	}
	return &domain.AIRequestRecord{
		TenantID:       tenantID,
		IdempotencyKey: idempotencyKey,
		Status:         status,
		ErrorMessage:   patch.ErrorMessage,
	}, nil
}

func (s *fakeAIRequestStore) ReleaseAIRequestClaim(_ context.Context, tenantID, idempotencyKey string, attemptCount int, releasedAt time.Time) (*domain.AIRequestRecord, error) {
	s.releaseCalls++
	s.releasedTenant = tenantID
	s.releasedKey = idempotencyKey
	s.releasedAttempt = attemptCount
	if s.releaseErr != nil {
		return nil, s.releaseErr
	}
	return &domain.AIRequestRecord{
		TenantID:       tenantID,
		IdempotencyKey: idempotencyKey,
		Status:         domain.AIRequestStatusProcessing,
	}, nil
}

func TestLiveChatInputUsecaseHandleChatEventCallsRuntime(t *testing.T) {
	now := time.Date(2026, 6, 19, 10, 0, 0, 0, time.UTC)
	runtime := &fakeLiveInputRuntime{}
	store := &fakeAIRequestStore{}
	uc := NewLiveChatInputUsecase(runtime, nil, LiveChatInputOptions{
		CallbackURL: "https://api.example.com/webhooks/ai/events/",
		OutputRequested: domain.LiveChatOutputRequested{
			Text: true,
		},
		IdempotencyStore: store,
		Clock:            func() time.Time { return now },
	})

	result, err := uc.HandleChatEvent(context.Background(), eventbus.Event{
		EventID:       "evt-chat-1",
		EventType:     domain.TopicChatMessageApproved,
		EventVersion:  "1.0",
		TenantID:      "tenant-1",
		SessionID:     "stream-1",
		CorrelationID: "trace-1",
		OccurredAt:    now,
		Payload: map[string]any{
			"request_id":          "req-chat-1",
			"idempotency_key":     "chat:tenant-1:stream-1:tiktok:msg-1",
			"tenant_id":           "tenant-1",
			"session_id":          "stream-1",
			"platform":            "tiktok",
			"platform_message_id": "msg-1",
			"user_id":             "viewer-1",
			"user_name":           "Huy",
			"message":             "  Gia bao nhieu vay?  ",
			"language":            "vi",
			"metadata": map[string]any{
				"ai_session_id": "ai-sess-1",
				"output_requested": map[string]any{
					"audio": true,
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("HandleChatEvent() error = %v", err)
	}
	if result.Status != "accepted" || result.AIJobID != "ai-job-1" {
		t.Fatalf("result = %#v, want accepted ai-job-1", result)
	}
	if runtime.calls != 1 {
		t.Fatalf("runtime calls = %d, want 1", runtime.calls)
	}
	if runtime.aiSessionID != "ai-sess-1" {
		t.Fatalf("ai session = %s, want ai-sess-1", runtime.aiSessionID)
	}
	req := runtime.req
	if req.RequestID != "req-chat-1" || req.IdempotencyKey != "chat:tenant-1:stream-1:tiktok:msg-1" {
		t.Fatalf("request identity = %#v", req)
	}
	if req.TraceID != "trace-1" || req.CallbackURL != "https://api.example.com/webhooks/ai/events/" {
		t.Fatalf("trace/callback = %s/%s", req.TraceID, req.CallbackURL)
	}
	if req.Input.Type != domain.LiveChatInputType || req.Input.Platform != "tiktok" || req.Input.PlatformMessageID != "msg-1" {
		t.Fatalf("input identity = %#v", req.Input)
	}
	if req.Input.Message != "  Gia bao nhieu vay?  " {
		t.Fatalf("message = %q, want exact source text", req.Input.Message)
	}
	if !req.OutputRequested.Text || !req.OutputRequested.Audio || req.OutputRequested.Video {
		t.Fatalf("output = %#v, want text+audio only", req.OutputRequested)
	}
	if store.claimedRecord == nil {
		t.Fatal("idempotency claim was not recorded")
	}
	if store.claimedRecord.IdempotencyKey != "chat:tenant-1:stream-1:tiktok:msg-1" {
		t.Fatalf("claimed key = %s", store.claimedRecord.IdempotencyKey)
	}
	if len(store.claimedRecord.PayloadHash) != 64 {
		t.Fatalf("payload hash length = %d, want sha256 hex", len(store.claimedRecord.PayloadHash))
	}
	if store.completeCalls != 1 || store.completedTenant != "tenant-1" || store.completedKey != "chat:tenant-1:stream-1:tiktok:msg-1" {
		t.Fatalf("complete calls/identity = %d/%s/%s", store.completeCalls, store.completedTenant, store.completedKey)
	}
	if store.completedPatch.AIJobID != "ai-job-1" {
		t.Fatalf("completed ai job = %s, want ai-job-1", store.completedPatch.AIJobID)
	}
	if store.completedAttempt != 1 {
		t.Fatalf("completed attempt = %d, want the granted claim attempt 1", store.completedAttempt)
	}
}

// A reclaim grants a later attempt number than the record the worker offered.
// The write must be fenced on what the store actually granted, otherwise the
// fence would refuse the very write that legitimately owns the lease.
func TestLiveChatInputUsecaseWritesWithTheGrantedClaimAttempt(t *testing.T) {
	runtime := &fakeLiveInputRuntime{}
	store := &fakeAIRequestStore{
		claim: &domain.AIRequestClaim{
			Record:    &domain.AIRequestRecord{TenantID: "tenant-1", IdempotencyKey: "idem-1", AttemptCount: 2},
			Acquired:  true,
			Duplicate: true,
		},
	}
	uc := NewLiveChatInputUsecase(runtime, nil, LiveChatInputOptions{
		IdempotencyStore: store,
	})

	if _, err := uc.HandleChatEvent(context.Background(), eventbus.Event{
		EventID:   "evt-chat-1",
		EventType: domain.TopicChatMessageApproved,
		TenantID:  "tenant-1",
		SessionID: "stream-1",
		Payload: map[string]any{
			"request_id":          "req-chat-1",
			"idempotency_key":     "idem-1",
			"tenant_id":           "tenant-1",
			"session_id":          "stream-1",
			"ai_session_id":       "ai-sess-1",
			"platform":            "tiktok",
			"platform_message_id": "msg-1",
			"message":             "Hello",
		},
	}); err != nil {
		t.Fatalf("HandleChatEvent() error = %v", err)
	}
	if store.completedAttempt != 2 {
		t.Fatalf("completed attempt = %d, want the reclaimed claim attempt 2", store.completedAttempt)
	}
}

func TestLiveChatInputUsecaseAttachesAIContext(t *testing.T) {
	now := time.Date(2026, 7, 9, 12, 0, 0, 0, time.UTC)
	runtime := &fakeLiveInputRuntime{}
	builder := &fakeLiveChatContextBuilder{
		contextPayload: &domain.AIContextEnvelope{
			Version:     domain.AIContextVersion,
			Source:      "livento_backend",
			GeneratedAt: now,
			TenantID:    "tenant-1",
			SessionID:   "stream-1",
			RequestID:   "req-chat-1",
			Guardrails:  domain.DefaultAIContextGuardrails(),
			Products: []domain.AIProductContext{
				{ID: "product-1", SKU: "sku-001", Name: "Demo product", Status: "active"},
			},
		},
	}
	store := &fakeAIRequestStore{}
	uc := NewLiveChatInputUsecase(runtime, nil, LiveChatInputOptions{
		DefaultAISessionID: "ai-sess-1",
		AIContextBuilder:   builder,
		IdempotencyStore:   store,
		Clock:              func() time.Time { return now },
	})

	result, err := uc.HandleChatEvent(context.Background(), eventbus.Event{
		EventID:      "evt-chat-1",
		EventType:    domain.TopicChatMessageApproved,
		EventVersion: "1.0",
		TenantID:     "tenant-1",
		SessionID:    "stream-1",
		OccurredAt:   now,
		Payload: map[string]any{
			"request_id":          "req-chat-1",
			"idempotency_key":     "idem-chat-1",
			"tenant_id":           "tenant-1",
			"session_id":          "stream-1",
			"platform":            "tiktok",
			"platform_message_id": "msg-1",
			"user_id":             "viewer-1",
			"message":             "How much?",
		},
	})
	if err != nil {
		t.Fatalf("HandleChatEvent() error = %v", err)
	}
	if result.Status != "accepted" {
		t.Fatalf("result = %#v, want accepted", result)
	}
	if builder.calls != 1 || builder.requestID != "req-chat-1" || builder.idempotencyKey != "idem-chat-1" {
		t.Fatalf("builder calls/identity = %d/%s/%s", builder.calls, builder.requestID, builder.idempotencyKey)
	}
	if runtime.req.Context == nil || len(runtime.req.Context.Products) != 1 {
		t.Fatalf("runtime context = %#v", runtime.req.Context)
	}
	if store.claimedRecord == nil || store.claimedRecord.RequestPayload["context"] == nil {
		t.Fatalf("idempotency payload missing context: %#v", store.claimedRecord)
	}
}

func TestLiveChatInputUsecaseContextFailureDoesNotCallRuntime(t *testing.T) {
	runtime := &fakeLiveInputRuntime{}
	builder := &fakeLiveChatContextBuilder{err: fmt.Errorf("context database unavailable")}
	uc := NewLiveChatInputUsecase(runtime, nil, LiveChatInputOptions{
		DefaultAISessionID: "ai-sess-1",
		AIContextBuilder:   builder,
	})

	result, err := uc.HandleChatEvent(context.Background(), eventbus.Event{
		EventID:   "evt-chat-1",
		EventType: domain.TopicChatMessageApproved,
		TenantID:  "tenant-1",
		SessionID: "stream-1",
		Payload: map[string]any{
			"tenant_id":           "tenant-1",
			"session_id":          "stream-1",
			"platform":            "tiktok",
			"platform_message_id": "msg-1",
			"message":             "How much?",
		},
	})
	if err == nil {
		t.Fatal("HandleChatEvent() error = nil, want context error")
	}
	if result == nil || result.Status != "failed" || result.Reason != "context_build_failed" {
		t.Fatalf("result = %#v, want failed context_build_failed", result)
	}
	if runtime.calls != 0 {
		t.Fatalf("runtime calls = %d, want 0", runtime.calls)
	}
}

func TestLiveChatInputUsecaseSkipsMissingAISessionID(t *testing.T) {
	runtime := &fakeLiveInputRuntime{}
	uc := NewLiveChatInputUsecase(runtime, nil, LiveChatInputOptions{})

	result, err := uc.HandleChatEvent(context.Background(), eventbus.Event{
		EventID:      "evt-chat-1",
		EventType:    domain.TopicChatMessageApproved,
		EventVersion: "1.0",
		TenantID:     "tenant-1",
		SessionID:    "stream-1",
		Payload: map[string]any{
			"tenant_id":           "tenant-1",
			"session_id":          "stream-1",
			"platform":            "tiktok",
			"platform_message_id": "msg-1",
			"message":             "Hello",
		},
	})
	if err != nil {
		t.Fatalf("HandleChatEvent() error = %v", err)
	}
	if result.Status != "skipped" || result.Reason != "missing_ai_session_id" {
		t.Fatalf("result = %#v, want skipped missing_ai_session_id", result)
	}
	if runtime.calls != 0 {
		t.Fatalf("runtime calls = %d, want 0", runtime.calls)
	}
}

func TestLiveChatInputUsecaseSkipsModerationBlocked(t *testing.T) {
	runtime := &fakeLiveInputRuntime{}
	uc := NewLiveChatInputUsecase(runtime, nil, LiveChatInputOptions{
		DefaultAISessionID: "ai-sess-default",
	})

	result, err := uc.HandleChatEvent(context.Background(), eventbus.Event{
		EventID:      "evt-chat-1",
		EventType:    domain.TopicChatMessageApproved,
		EventVersion: "1.0",
		TenantID:     "tenant-1",
		SessionID:    "stream-1",
		Payload: map[string]any{
			"tenant_id":           "tenant-1",
			"session_id":          "stream-1",
			"platform":            "tiktok",
			"platform_message_id": "msg-1",
			"message":             "blocked content",
			"metadata": map[string]any{
				"moderation": map[string]any{"status": "blocked"},
			},
		},
	})
	if err != nil {
		t.Fatalf("HandleChatEvent() error = %v", err)
	}
	if result.Status != "skipped" || result.Reason != "moderation_blocked" {
		t.Fatalf("result = %#v, want skipped moderation_blocked", result)
	}
	if runtime.calls != 0 {
		t.Fatalf("runtime calls = %d, want 0", runtime.calls)
	}
}

func TestLiveChatInputUsecaseSkipsModerationEscalated(t *testing.T) {
	runtime := &fakeLiveInputRuntime{}
	uc := NewLiveChatInputUsecase(runtime, nil, LiveChatInputOptions{
		DefaultAISessionID: "ai-sess-default",
	})

	result, err := uc.HandleChatEvent(context.Background(), eventbus.Event{
		EventID:      "evt-chat-1",
		EventType:    domain.TopicChatMessageApproved,
		EventVersion: "1.0",
		TenantID:     "tenant-1",
		SessionID:    "stream-1",
		Payload: map[string]any{
			"tenant_id":           "tenant-1",
			"session_id":          "stream-1",
			"platform":            "tiktok",
			"platform_message_id": "msg-1",
			"message":             "needs human review",
			"metadata": map[string]any{
				"moderation": map[string]any{"status": "escalated"},
			},
		},
	})
	if err != nil {
		t.Fatalf("HandleChatEvent() error = %v", err)
	}
	if result.Status != "skipped" || result.Reason != "moderation_blocked" {
		t.Fatalf("result = %#v, want skipped moderation_blocked", result)
	}
	if runtime.calls != 0 {
		t.Fatalf("runtime calls = %d, want 0", runtime.calls)
	}
}

func TestLiveChatInputUsecaseRetriesRuntimeFailure(t *testing.T) {
	runtime := &fakeLiveInputRuntime{failuresRemaining: 1}
	uc := NewLiveChatInputUsecase(runtime, nil, LiveChatInputOptions{
		DefaultAISessionID: "ai-sess-default",
		RequestTimeout:     time.Second,
		RetryBackoffs:      []time.Duration{time.Nanosecond},
	})

	result, err := uc.HandleChatEvent(context.Background(), eventbus.Event{
		EventID:      "evt-chat-1",
		EventType:    domain.TopicChatMessageApproved,
		EventVersion: "1.0",
		TenantID:     "tenant-1",
		SessionID:    "stream-1",
		Payload: map[string]any{
			"tenant_id":           "tenant-1",
			"session_id":          "stream-1",
			"platform":            "tiktok",
			"platform_message_id": "msg-1",
			"message":             "Hello",
		},
	})
	if err != nil {
		t.Fatalf("HandleChatEvent() error = %v", err)
	}
	if result.Status != "accepted" {
		t.Fatalf("status = %s, want accepted", result.Status)
	}
	if runtime.calls != 2 {
		t.Fatalf("runtime calls = %d, want 2", runtime.calls)
	}
}

func TestLiveChatInputUsecaseInvalidPayloadReturnsSkippedError(t *testing.T) {
	uc := NewLiveChatInputUsecase(&fakeLiveInputRuntime{}, nil, LiveChatInputOptions{})

	result, err := uc.HandleChatEvent(context.Background(), eventbus.Event{
		EventID:      "evt-chat-1",
		EventType:    domain.TopicChatMessageApproved,
		EventVersion: "1.0",
		TenantID:     "tenant-1",
		Payload:      make(chan int),
	})
	if !errors.Is(err, domain.ErrLiveChatInputSkipped) {
		t.Fatalf("error = %v, want ErrLiveChatInputSkipped", err)
	}
	if result == nil || result.Status != "skipped" || result.Reason != "invalid_payload" {
		t.Fatalf("result = %#v, want skipped invalid_payload", result)
	}
}

func TestLiveChatInputUsecaseRejectsRawChatEvent(t *testing.T) {
	runtime := &fakeLiveInputRuntime{}
	uc := NewLiveChatInputUsecase(runtime, nil, LiveChatInputOptions{})

	result, err := uc.HandleChatEvent(context.Background(), eventbus.Event{
		EventID:   "evt-raw-1",
		EventType: domain.TopicChatMessageReceived,
		TenantID:  "tenant-1",
	})
	if err != nil {
		t.Fatalf("HandleChatEvent() error = %v", err)
	}
	if result.Status != "skipped" || result.Reason != "unsupported_event_type" {
		t.Fatalf("result = %#v, want unsupported raw event", result)
	}
	if runtime.calls != 0 {
		t.Fatalf("runtime calls = %d, want 0", runtime.calls)
	}
}

func TestLiveChatInputUsecaseDuplicateCompletedDoesNotCallRuntime(t *testing.T) {
	runtime := &fakeLiveInputRuntime{}
	store := &fakeAIRequestStore{
		claim: &domain.AIRequestClaim{
			Duplicate: true,
			Record: &domain.AIRequestRecord{
				TenantID:       "tenant-1",
				StreamID:       "stream-1",
				RequestID:      "req-chat-1",
				IdempotencyKey: "idem-1",
				AISessionID:    "ai-sess-1",
				AIJobID:        "ai-job-existing",
				Status:         domain.AIRequestStatusCompleted,
			},
		},
	}
	uc := NewLiveChatInputUsecase(runtime, nil, LiveChatInputOptions{
		IdempotencyStore: store,
	})

	result, err := uc.HandleChatEvent(context.Background(), eventbus.Event{
		EventID:   "evt-chat-1",
		EventType: domain.TopicChatMessageApproved,
		TenantID:  "tenant-1",
		SessionID: "stream-1",
		Payload: map[string]any{
			"request_id":          "req-chat-1",
			"idempotency_key":     "idem-1",
			"tenant_id":           "tenant-1",
			"session_id":          "stream-1",
			"ai_session_id":       "ai-sess-1",
			"platform":            "tiktok",
			"platform_message_id": "msg-1",
			"message":             "Hello",
		},
	})
	if err != nil {
		t.Fatalf("HandleChatEvent() error = %v", err)
	}
	if result.Status != "duplicate" || result.Reason != "already_completed" || result.AIJobID != "ai-job-existing" {
		t.Fatalf("result = %#v, want duplicate completed", result)
	}
	if runtime.calls != 0 {
		t.Fatalf("runtime calls = %d, want 0", runtime.calls)
	}
}

func TestLiveChatInputUsecaseIdempotencyConflictDoesNotCallRuntime(t *testing.T) {
	runtime := &fakeLiveInputRuntime{}
	store := &fakeAIRequestStore{
		claim: &domain.AIRequestClaim{
			Duplicate: true,
			Conflict:  true,
			Record: &domain.AIRequestRecord{
				TenantID:       "tenant-1",
				StreamID:       "stream-1",
				RequestID:      "req-existing",
				IdempotencyKey: "idem-1",
				AISessionID:    "ai-sess-1",
				Status:         domain.AIRequestStatusCompleted,
			},
		},
	}
	uc := NewLiveChatInputUsecase(runtime, nil, LiveChatInputOptions{
		IdempotencyStore: store,
	})

	result, err := uc.HandleChatEvent(context.Background(), eventbus.Event{
		EventID:   "evt-chat-1",
		EventType: domain.TopicChatMessageApproved,
		TenantID:  "tenant-1",
		SessionID: "stream-1",
		Payload: map[string]any{
			"request_id":          "req-chat-1",
			"idempotency_key":     "idem-1",
			"tenant_id":           "tenant-1",
			"session_id":          "stream-1",
			"ai_session_id":       "ai-sess-1",
			"platform":            "tiktok",
			"platform_message_id": "msg-1",
			"message":             "Different message",
		},
	})
	if err != nil {
		t.Fatalf("HandleChatEvent() error = %v", err)
	}
	if result.Status != "skipped" || result.Reason != "idempotency_conflict" {
		t.Fatalf("result = %#v, want skipped conflict", result)
	}
	if runtime.calls != 0 {
		t.Fatalf("runtime calls = %d, want 0", runtime.calls)
	}
}

func TestLiveChatInputUsecaseRuntimeFailureMarksIdempotencyFailed(t *testing.T) {
	runtime := &fakeLiveInputRuntime{alwaysFail: true}
	store := &fakeAIRequestStore{}
	uc := NewLiveChatInputUsecase(runtime, nil, LiveChatInputOptions{
		IdempotencyStore:   store,
		DefaultAISessionID: "ai-sess-default",
		RequestTimeout:     time.Second,
		RetryBackoffs:      []time.Duration{time.Nanosecond},
	})

	_, err := uc.HandleChatEvent(context.Background(), eventbus.Event{
		EventID:   "evt-chat-1",
		EventType: domain.TopicChatMessageApproved,
		TenantID:  "tenant-1",
		SessionID: "stream-1",
		Payload: map[string]any{
			"request_id":          "req-chat-1",
			"idempotency_key":     "idem-1",
			"tenant_id":           "tenant-1",
			"session_id":          "stream-1",
			"platform":            "tiktok",
			"platform_message_id": "msg-1",
			"message":             "Hello",
		},
	})
	if err == nil {
		t.Fatal("HandleChatEvent() error = nil, want runtime error")
	}
	if store.failCalls != 1 || store.failedTenant != "tenant-1" || store.failedKey != "idem-1" {
		t.Fatalf("fail calls/identity = %d/%s/%s", store.failCalls, store.failedTenant, store.failedKey)
	}
	if store.failedPatch.ErrorMessage == "" {
		t.Fatal("failed error message is empty")
	}
}
