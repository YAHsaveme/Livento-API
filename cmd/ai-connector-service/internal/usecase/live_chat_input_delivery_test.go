package usecase

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/eventbus"
)

type deliveryRuntime struct {
	calls      int
	status     string
	reason     string
	alwaysFail bool
	err        error
}

func (r *deliveryRuntime) SubmitLiveInput(_ context.Context, _ string, req domain.LiveChatInputRequest) (domain.LiveChatInputResponse, error) {
	r.calls++
	if r.alwaysFail {
		if r.err != nil {
			return domain.LiveChatInputResponse{}, r.err
		}
		return domain.LiveChatInputResponse{}, errors.New("runtime unavailable")
	}
	return domain.LiveChatInputResponse{RequestID: req.RequestID, Status: r.status, AIJobID: "ai-job-1", Reason: r.reason}, nil
}

func deliveryEvent(now time.Time) eventbus.Event {
	return eventbus.Event{
		EventID:    "evt-chat-1",
		EventType:  domain.TopicChatMessageApproved,
		TenantID:   "tenant-1",
		SessionID:  "stream-1",
		OccurredAt: now,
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
	}
}

func deliveryUsecase(runtime *deliveryRuntime, store *fakeAIRequestStore, now time.Time) *LiveChatInputUsecase {
	return NewLiveChatInputUsecase(runtime, nil, LiveChatInputOptions{
		DefaultAISessionID: "ai-sess-1",
		IdempotencyStore:   store,
		RetryBackoffs:      []time.Duration{time.Millisecond, time.Millisecond},
		RequestTimeout:     time.Second,
		Clock:              func() time.Time { return now },
	})
}

func TestHandleChatEventReportsRetryExhaustionExplicitly(t *testing.T) {
	now := time.Date(2026, 9, 28, 10, 0, 0, 0, time.UTC)
	runtime := &deliveryRuntime{alwaysFail: true}
	store := &fakeAIRequestStore{}
	uc := deliveryUsecase(runtime, store, now)

	result, err := uc.HandleChatEvent(context.Background(), deliveryEvent(now))
	if !errors.Is(err, domain.ErrLiveChatRetryExhausted) {
		t.Fatalf("HandleChatEvent() error = %v, want explicit exhaustion", err)
	}
	if result.Status != domain.LiveChatDeliveryStatusNonDeliverable {
		t.Fatalf("status = %q, want non_deliverable, never a silent drop", result.Status)
	}
	if result.Attempts != 3 {
		t.Fatalf("attempts = %d, want the bounded attempt count", result.Attempts)
	}
}

func TestHandleChatEventKeepsIdentityAfterNotReady(t *testing.T) {
	now := time.Date(2026, 9, 28, 10, 0, 0, 0, time.UTC)
	runtime := &deliveryRuntime{status: domain.LiveChatDeliveryStatusNotReady}
	store := &fakeAIRequestStore{}
	uc := deliveryUsecase(runtime, store, now)

	result, err := uc.HandleChatEvent(context.Background(), deliveryEvent(now))
	if err != nil {
		t.Fatalf("HandleChatEvent() error = %v, want an unresolved outcome, not a transport error", err)
	}
	if result.Status != domain.LiveChatDeliveryStatusNotReady {
		t.Fatalf("status = %q, want not_ready preserved", result.Status)
	}
	if store.completeCalls != 0 {
		t.Fatalf("complete calls = %d, want a retryable outcome to not consume the identity", store.completeCalls)
	}
}

func TestHandleChatEventClosesIdentityForTerminalAcceptance(t *testing.T) {
	now := time.Date(2026, 9, 28, 10, 0, 0, 0, time.UTC)
	runtime := &deliveryRuntime{status: domain.LiveChatDeliveryStatusConsumed}
	store := &fakeAIRequestStore{}
	uc := deliveryUsecase(runtime, store, now)

	result, err := uc.HandleChatEvent(context.Background(), deliveryEvent(now))
	if err != nil {
		t.Fatalf("HandleChatEvent() error = %v, want a terminal outcome acked", err)
	}
	if result.Status != domain.LiveChatDeliveryStatusConsumed {
		t.Fatalf("status = %q, want consumed preserved", result.Status)
	}
	if store.completeCalls != 1 {
		t.Fatalf("complete calls = %d, want a delivered outcome to close the identity", store.completeCalls)
	}
}

func TestHandleChatEventDoesNotDuplicateActionAfterAmbiguousTimeout(t *testing.T) {
	now := time.Date(2026, 9, 28, 10, 0, 0, 0, time.UTC)
	runtime := &deliveryRuntime{alwaysFail: true, err: domain.ErrAIRuntimeUnavailable}
	// The claim store already holds this identity as processing under a live
	// lock: an earlier attempt may have been accepted upstream before the
	// timeout, so a redelivery must not start a second action.
	store := &fakeAIRequestStore{claim: &domain.AIRequestClaim{
		Record: &domain.AIRequestRecord{
			TenantID:       "tenant-1",
			IdempotencyKey: "idem-chat-1",
			Status:         domain.AIRequestStatusProcessing,
		},
		Acquired:  false,
		Duplicate: true,
	}}
	uc := deliveryUsecase(runtime, store, now)

	result, err := uc.HandleChatEvent(context.Background(), deliveryEvent(now))
	if err != nil {
		t.Fatalf("HandleChatEvent() error = %v, want a duplicate, not a second action", err)
	}
	if result.Status != "duplicate" {
		t.Fatalf("status = %q, want duplicate", result.Status)
	}
	if runtime.calls != 0 {
		t.Fatalf("runtime calls = %d, want no second submit after an ambiguous timeout", runtime.calls)
	}
}

func TestHandleChatEventRejectsStaleClaimCompletion(t *testing.T) {
	now := time.Date(2026, 9, 28, 10, 0, 0, 0, time.UTC)
	runtime := &deliveryRuntime{status: domain.LiveChatDeliveryStatusRouted}
	store := &fakeAIRequestStore{completeErr: domain.ErrAIRequestStaleClaim}
	uc := deliveryUsecase(runtime, store, now)

	result, err := uc.HandleChatEvent(context.Background(), deliveryEvent(now))
	if !errors.Is(err, domain.ErrAIRequestStaleClaim) {
		t.Fatalf("HandleChatEvent() error = %v, want the stale claim surfaced", err)
	}
	if result.Status != "failed" {
		t.Fatalf("status = %q, want failed when a stale worker cannot complete", result.Status)
	}
}

// A rejected event is terminal but it was NOT delivered. Writing completed
// would claim the comment reached the host, so the identity must close as
// non_deliverable carrying the Runtime's own reason.
func TestHandleChatEventClosesRejectedAsNonDeliverableWithReason(t *testing.T) {
	now := time.Date(2026, 9, 28, 10, 0, 0, 0, time.UTC)
	runtime := &deliveryRuntime{status: domain.LiveChatDeliveryStatusRejected, reason: "moderation_blocked"}
	store := &fakeAIRequestStore{}
	uc := deliveryUsecase(runtime, store, now)

	result, err := uc.HandleChatEvent(context.Background(), deliveryEvent(now))
	if err != nil {
		t.Fatalf("HandleChatEvent() error = %v, want a terminal outcome acked", err)
	}
	if result.Status != domain.LiveChatDeliveryStatusRejected {
		t.Fatalf("status = %q, want rejected preserved", result.Status)
	}
	if result.Reason != "moderation_blocked" {
		t.Fatalf("reason = %q, want the runtime reason surfaced", result.Reason)
	}
	if store.completeCalls != 0 {
		t.Fatalf("complete calls = %d, want a refused event never recorded as delivered", store.completeCalls)
	}
	if store.failCalls != 1 {
		t.Fatalf("fail calls = %d, want the identity closed as non_deliverable", store.failCalls)
	}
	if store.failedPatch.Status != domain.AIRequestStatusNonDeliverable {
		t.Fatalf("failed status = %q, want non_deliverable", store.failedPatch.Status)
	}
	if store.failedPatch.ErrorMessage != "moderation_blocked" {
		t.Fatalf("error message = %q, want the reason to explain itself later", store.failedPatch.ErrorMessage)
	}
}

// The Runtime's own non_deliverable verdict is honoured the same way; the two
// statuses differ in wording, not in being permanent.
func TestHandleChatEventClosesNonDeliverableVerdictAsTerminal(t *testing.T) {
	now := time.Date(2026, 9, 28, 10, 0, 0, 0, time.UTC)
	runtime := &deliveryRuntime{status: domain.LiveChatDeliveryStatusNonDeliverable, reason: "session_ended"}
	store := &fakeAIRequestStore{}
	uc := deliveryUsecase(runtime, store, now)

	result, err := uc.HandleChatEvent(context.Background(), deliveryEvent(now))
	if err != nil {
		t.Fatalf("HandleChatEvent() error = %v", err)
	}
	if result.Status != domain.LiveChatDeliveryStatusNonDeliverable {
		t.Fatalf("status = %q, want non_deliverable", result.Status)
	}
	if store.failCalls != 1 || store.failedPatch.Status != domain.AIRequestStatusNonDeliverable {
		t.Fatalf("identity closed as %v/%q, want non_deliverable", store.failCalls, store.failedPatch.Status)
	}
}

// A redelivery of an identity the Runtime already refused must report the same
// terminal truth, not fall through to the generic duplicate reason.
func TestDuplicateResultReportsAlreadyNonDeliverable(t *testing.T) {
	record := &domain.AIRequestRecord{
		TenantID:       "tenant-1",
		RequestID:      "req-chat-1",
		IdempotencyKey: "idem-chat-1",
		Status:         domain.AIRequestStatusNonDeliverable,
	}

	result := duplicateResultFromAIRequest(deliveryEvent(time.Now()), record, domain.LiveChatOutputRequested{Text: true})
	if result.Reason != "already_non_deliverable" {
		t.Fatalf("reason = %q, want already_non_deliverable", result.Reason)
	}
}

// A 404 still spends the bounded budget like any other transport failure — it
// is not short-circuited into a final verdict. Only once that budget is spent
// does the reason say the session is gone, so a reader is not left assuming a
// flaky transport and a future attempt worth making.
func TestHandleChatEventNamesMissingSessionAfterRetryExhaustion(t *testing.T) {
	now := time.Date(2026, 9, 28, 10, 0, 0, 0, time.UTC)
	runtime := &deliveryRuntime{alwaysFail: true, err: &AIRuntimeHTTPError{StatusCode: http.StatusNotFound, Detail: "AI session not found"}}
	store := &fakeAIRequestStore{}
	uc := deliveryUsecase(runtime, store, now)

	result, err := uc.HandleChatEvent(context.Background(), deliveryEvent(now))
	if !errors.Is(err, domain.ErrLiveChatRetryExhausted) {
		t.Fatalf("HandleChatEvent() error = %v, want exhaustion after the bounded attempts", err)
	}
	if result.Status != domain.LiveChatDeliveryStatusNonDeliverable {
		t.Fatalf("status = %q, want non_deliverable", result.Status)
	}
	if result.Reason != "ai_runtime_session_not_found" {
		t.Fatalf("reason = %q, want the missing session named", result.Reason)
	}
	if result.Attempts != 3 {
		t.Fatalf("attempts = %d, want the 404 to have spent the bounded budget", result.Attempts)
	}
}

// A plain transport exhaustion keeps its own reason; naming a missing session
// when the upstream never said so would be a guess.
func TestHandleChatEventKeepsGenericReasonForPlainTransportFailure(t *testing.T) {
	now := time.Date(2026, 9, 28, 10, 0, 0, 0, time.UTC)
	runtime := &deliveryRuntime{alwaysFail: true, err: errors.New("connection reset")}
	store := &fakeAIRequestStore{}
	uc := deliveryUsecase(runtime, store, now)

	result, _ := uc.HandleChatEvent(context.Background(), deliveryEvent(now))
	if result.Reason != "delivery_retry_exhausted" {
		t.Fatalf("reason = %q, want delivery_retry_exhausted", result.Reason)
	}
}
