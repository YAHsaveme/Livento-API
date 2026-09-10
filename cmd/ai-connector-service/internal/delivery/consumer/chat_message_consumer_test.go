package consumer

import (
	"context"
	"errors"
	"testing"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/eventbus"
)

type fakeChatHandler struct {
	result *domain.LiveChatInputResult
	err    error
}

func (h fakeChatHandler) HandleChatEvent(context.Context, eventbus.Event) (*domain.LiveChatInputResult, error) {
	return h.result, h.err
}

func TestChatMessageConsumerSwallowsSkippedPayloadErrors(t *testing.T) {
	consumer := NewChatMessageConsumer(fakeChatHandler{
		result: &domain.LiveChatInputResult{Status: "skipped", Reason: "invalid_payload"},
		err:    domain.ErrLiveChatInputSkipped,
	}, nil)

	err := consumer.Handle(context.Background(), eventbus.Event{EventID: "evt-1", EventType: domain.TopicChatMessageReceived})
	if err != nil {
		t.Fatalf("Handle() error = %v, want nil for skipped event", err)
	}
}

func TestChatMessageConsumerReturnsRuntimeErrors(t *testing.T) {
	wantErr := errors.New("runtime unavailable")
	consumer := NewChatMessageConsumer(fakeChatHandler{
		result: &domain.LiveChatInputResult{Status: "failed", Reason: "runtime_call_failed"},
		err:    wantErr,
	}, nil)

	err := consumer.Handle(context.Background(), eventbus.Event{EventID: "evt-1", EventType: domain.TopicChatMessageReceived})
	if !errors.Is(err, wantErr) {
		t.Fatalf("Handle() error = %v, want runtime error", err)
	}
}
