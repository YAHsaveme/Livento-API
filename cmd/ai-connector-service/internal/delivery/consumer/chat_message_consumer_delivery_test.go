package consumer

import (
	"context"
	"errors"
	"testing"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/eventbus"
)

type deliveryResultHandler struct {
	result *domain.LiveChatInputResult
	err    error
}

func (h deliveryResultHandler) HandleChatEvent(context.Context, eventbus.Event) (*domain.LiveChatInputResult, error) {
	return h.result, h.err
}

func handleDelivery(t *testing.T, result *domain.LiveChatInputResult, err error) error {
	t.Helper()
	c := NewChatMessageConsumer(deliveryResultHandler{result: result, err: err}, nil)
	return c.Handle(context.Background(), eventbus.Event{EventID: "evt-1", EventType: domain.TopicChatMessageApproved})
}

func TestConsumerDoesNotAckNotReadyAsDelivered(t *testing.T) {
	err := handleDelivery(t, &domain.LiveChatInputResult{
		Status: domain.LiveChatDeliveryStatusNotReady, Reason: "no_coordinator",
	}, nil)

	if err == nil {
		t.Fatal("Handle() error = nil, want not-ready withheld from the broker as delivered")
	}
	if !errors.Is(err, domain.ErrLiveChatDeliveryRetryable) {
		t.Fatalf("Handle() error = %v, want retryable", err)
	}
}

func TestConsumerDoesNotAckUnknownAsDelivered(t *testing.T) {
	err := handleDelivery(t, &domain.LiveChatInputResult{
		Status: domain.LiveChatDeliveryStatusUnknown,
	}, nil)

	if err == nil {
		t.Fatal("Handle() error = nil, want absent truth withheld from the broker as delivered")
	}
}

func TestConsumerAcksTerminalRejection(t *testing.T) {
	for _, status := range []string{
		domain.LiveChatDeliveryStatusRejected,
		domain.LiveChatDeliveryStatusNonDeliverable,
	} {
		err := handleDelivery(t, &domain.LiveChatInputResult{Status: status}, nil)
		if err != nil {
			t.Fatalf("Handle() with %s error = %v, want ack because retry cannot help", status, err)
		}
	}
}

func TestConsumerAcksDeliveredOutcomes(t *testing.T) {
	for _, status := range []string{
		domain.LiveChatDeliveryStatusAccepted,
		domain.LiveChatDeliveryStatusRouted,
		domain.LiveChatDeliveryStatusConsumed,
		domain.LiveChatDeliveryStatusDuplicate,
	} {
		err := handleDelivery(t, &domain.LiveChatInputResult{Status: status}, nil)
		if err != nil {
			t.Fatalf("Handle() with %s error = %v, want ack", status, err)
		}
	}
}

func TestConsumerAcksExhaustedAsAuditedTerminalOutcome(t *testing.T) {
	err := handleDelivery(t, &domain.LiveChatInputResult{
		Status:   domain.LiveChatDeliveryStatusNonDeliverable,
		Reason:   "delivery_retry_exhausted",
		Attempts: 3,
	}, nil)
	if err != nil {
		t.Fatalf("Handle() error = %v, want exhaustion acked as audited", err)
	}
}

func TestConsumerSurfacesExhaustedErrorToBroker(t *testing.T) {
	exhausted := &domain.LiveChatRetryExhaustedError{Attempts: 3, Cause: errors.New("runtime unavailable")}

	err := handleDelivery(t, &domain.LiveChatInputResult{
		Status:   domain.LiveChatDeliveryStatusNotReady,
		Attempts: 3,
	}, exhausted)

	if !errors.Is(err, domain.ErrLiveChatRetryExhausted) {
		t.Fatalf("Handle() error = %v, want explicit exhaustion", err)
	}
}
