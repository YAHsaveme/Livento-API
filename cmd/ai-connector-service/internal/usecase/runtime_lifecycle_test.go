package usecase

import (
	"context"
	"errors"
	"testing"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/eventbus"
)

type lifecycleControlStub struct {
	domain.AIRuntimeControlUsecase
	startResult    *domain.StartAIRuntimeSessionResponse
	startErr       error
	idempotencyKey string
}

func (s *lifecycleControlStub) StartSession(
	_ context.Context,
	_ string,
	_ string,
	_ string,
	idempotencyKey string,
	_ domain.StartAIRuntimeSessionRequest,
) (*domain.StartAIRuntimeSessionResponse, error) {
	s.idempotencyKey = idempotencyKey
	return s.startResult, s.startErr
}

type lifecycleNotifierStub struct {
	ready  *StreamRuntimeReadyNotification
	failed *StreamRuntimeFailedNotification
}

func (s *lifecycleNotifierStub) MarkRuntimeReady(_ context.Context, req StreamRuntimeReadyNotification) error {
	s.ready = &req
	return nil
}

func (s *lifecycleNotifierStub) MarkRuntimeFailed(_ context.Context, req StreamRuntimeFailedNotification) error {
	s.failed = &req
	return nil
}

type catalogPreparerStub struct {
	called bool
	err    error
}

func (s *catalogPreparerStub) Prepare(context.Context, string, string) error {
	s.called = true
	return s.err
}

func TestRuntimeLifecyclePrepareStartsCatalogAndMarksStreamReady(t *testing.T) {
	control := &lifecycleControlStub{startResult: &domain.StartAIRuntimeSessionResponse{
		Session: &domain.AIRuntimeSession{
			RuntimeSessionID: "runtime-1",
			LiveKitURL:       "ws://livekit.test",
			Status:           domain.AIRuntimeSessionStatusActive,
		},
	}}
	notifier := &lifecycleNotifierStub{}
	catalog := &catalogPreparerStub{}
	consumer := NewRuntimeLifecycleConsumer(control, notifier, RuntimeLifecycleOptions{
		CatalogPreparer: catalog,
	})

	err := consumer.Handle(context.Background(), eventbus.Event{
		EventID:   "event-42",
		EventType: TopicStreamPrepareRequested,
		TenantID:  "tenant-1",
		SessionID: "stream-1",
	})
	if err != nil {
		t.Fatalf("Handle() error = %v", err)
	}
	if control.idempotencyKey != "stream-prepare:event-42" {
		t.Fatalf("idempotency key = %q", control.idempotencyKey)
	}
	if !catalog.called {
		t.Fatal("catalog preparer was not called")
	}
	if notifier.ready == nil || notifier.ready.AISessionID != "runtime-1" {
		t.Fatalf("ready notification = %#v", notifier.ready)
	}
}

func TestRuntimeLifecycleStartFailureMarksStreamFailedWithoutPoisonRetry(t *testing.T) {
	control := &lifecycleControlStub{startErr: errors.New("runtime unavailable")}
	notifier := &lifecycleNotifierStub{}
	consumer := NewRuntimeLifecycleConsumer(control, notifier, RuntimeLifecycleOptions{})

	err := consumer.Handle(context.Background(), eventbus.Event{
		EventID:   "event-42",
		EventType: TopicStreamPrepareRequested,
		TenantID:  "tenant-1",
		SessionID: "stream-1",
	})
	if err != nil {
		t.Fatalf("Handle() error = %v, want nil after durable failed transition", err)
	}
	if notifier.failed == nil || notifier.failed.StreamSessionID != "stream-1" {
		t.Fatalf("failed notification = %#v", notifier.failed)
	}
}
