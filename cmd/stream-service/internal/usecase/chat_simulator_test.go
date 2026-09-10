package usecase

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

func TestChatSimulatorSimulateMessagePersistsAndPublishes(t *testing.T) {
	now := time.Date(2026, 6, 18, 10, 0, 0, 0, time.UTC)
	sessions := newMemoryRepo()
	sessions.sessions["sess-1"] = &domain.StreamSession{
		ID:       "sess-1",
		TenantID: "tenant-1",
		Platform: domain.PlatformTikTok,
		Status:   domain.StatusLive,
	}
	events := &memoryChatEventRepo{}
	publisher := &recordingChatPublisher{}
	uc := NewChatSimulatorUsecase(sessions, events, publisher, nil, ChatSimulatorOptions{
		Clock:        fixedClock{now: now},
		Enabled:      true,
		MaxBatchSize: 10,
	})

	msg, err := uc.SimulateMessage(context.Background(), "tenant-1", "sess-1", "user-1", domain.SimulateChatMessageRequest{
		Username:    "viewer_one",
		Message:     "How much is this?",
		MessageType: domain.ChatMessageTypeQuestion,
		Sentiment:   domain.ChatSentimentNeutral,
		Priority:    80,
		ProductID:   "sku-1",
	})
	if err != nil {
		t.Fatalf("SimulateMessage() error = %v", err)
	}
	if msg.Platform != domain.PlatformTikTok {
		t.Fatalf("platform = %s, want tiktok", msg.Platform)
	}
	if msg.MessageType != domain.ChatMessageTypeQuestion || msg.Priority != 80 {
		t.Fatalf("unexpected message: %+v", msg)
	}
	if len(events.events) != 1 {
		t.Fatalf("stored events = %d, want 1", len(events.events))
	}
	if len(publisher.events) != 1 {
		t.Fatalf("published events = %d, want 1", len(publisher.events))
	}
	if publisher.events[0].ID != msg.ID {
		t.Fatalf("published event id = %s, want %s", publisher.events[0].ID, msg.ID)
	}
}

func TestChatSimulatorScenarioGeneratesBatch(t *testing.T) {
	now := time.Date(2026, 6, 18, 10, 0, 0, 0, time.UTC)
	sessions := newMemoryRepo()
	sessions.sessions["sess-1"] = &domain.StreamSession{
		ID:       "sess-1",
		TenantID: "tenant-1",
		Platform: domain.PlatformTikTok,
		Status:   domain.StatusReady,
	}
	events := &memoryChatEventRepo{}
	uc := NewChatSimulatorUsecase(sessions, events, &recordingChatPublisher{}, nil, ChatSimulatorOptions{
		Clock:        fixedClock{now: now},
		Enabled:      true,
		MaxBatchSize: 10,
	})

	result, err := uc.SimulateScenario(context.Background(), "tenant-1", "sess-1", "user-1", domain.SimulateChatScenarioRequest{
		Scenario:   domain.ChatScenarioFlashSale,
		Count:      5,
		Seed:       42,
		ProductIDs: []string{"sku-a", "sku-b"},
	})
	if err != nil {
		t.Fatalf("SimulateScenario() error = %v", err)
	}
	if result.Count != 5 || len(result.Messages) != 5 {
		t.Fatalf("count = %d len = %d, want 5", result.Count, len(result.Messages))
	}
	if len(events.events) != 5 {
		t.Fatalf("stored events = %d, want 5", len(events.events))
	}
	for _, msg := range result.Messages {
		if msg.Metadata["scenario"] != string(domain.ChatScenarioFlashSale) {
			t.Fatalf("missing scenario metadata: %+v", msg.Metadata)
		}
	}
}

func TestChatSimulatorDisabled(t *testing.T) {
	uc := NewChatSimulatorUsecase(newMemoryRepo(), &memoryChatEventRepo{}, nil, nil, ChatSimulatorOptions{
		Enabled: false,
	})

	_, err := uc.SimulateMessage(context.Background(), "tenant-1", "sess-1", "user-1", domain.SimulateChatMessageRequest{
		Message: "hello",
	})
	if !errors.Is(err, domain.ErrChatSimulatorDisabled) {
		t.Fatalf("error = %v, want ErrChatSimulatorDisabled", err)
	}
}

type memoryChatEventRepo struct {
	events []*domain.SimulatedChatMessage
}

func (r *memoryChatEventRepo) CreateChatEvent(_ context.Context, event *domain.SimulatedChatMessage) error {
	clone := *event
	if event.Metadata != nil {
		clone.Metadata = cloneMetadata(event.Metadata)
	}
	r.events = append(r.events, &clone)
	return nil
}

func (r *memoryChatEventRepo) ListChatEvents(_ context.Context, filter domain.ChatEventFilter) ([]*domain.SimulatedChatMessage, error) {
	var out []*domain.SimulatedChatMessage
	for _, event := range r.events {
		if event.TenantID == filter.TenantID && event.SessionID == filter.SessionID {
			clone := *event
			if event.Metadata != nil {
				clone.Metadata = cloneMetadata(event.Metadata)
			}
			out = append(out, &clone)
		}
	}
	return out, nil
}

type recordingChatPublisher struct {
	events []*domain.SimulatedChatMessage
}

func (p *recordingChatPublisher) PublishChatEvent(_ context.Context, event *domain.SimulatedChatMessage) error {
	clone := *event
	if event.Metadata != nil {
		clone.Metadata = cloneMetadata(event.Metadata)
	}
	p.events = append(p.events, &clone)
	return nil
}
