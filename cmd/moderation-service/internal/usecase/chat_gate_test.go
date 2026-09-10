package usecase

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/livento/livento/cmd/moderation-service/internal/domain"
	"github.com/livento/livento/cmd/moderation-service/internal/ruleengine"
	"github.com/livento/livento/pkg/eventbus"
)

type chatGateClock struct {
	now time.Time
}

func (c chatGateClock) Now() time.Time { return c.now }

type fixedRuleEvaluator struct {
	result ruleengine.Result
}

func (e fixedRuleEvaluator) Evaluate(ruleengine.Input) ruleengine.Result { return e.result }

type publishedChatEvent struct {
	topic string
	event eventbus.Event
}

type recordingChatPublisher struct {
	events []publishedChatEvent
	err    error
}

func (p *recordingChatPublisher) Publish(_ context.Context, topic string, event eventbus.Event) error {
	if p.err != nil {
		return p.err
	}
	p.events = append(p.events, publishedChatEvent{topic: topic, event: event})
	return nil
}

type chatGateRepository struct {
	itemsByID          map[string]*domain.ModerationQueueItem
	itemsByIdempotency map[string]*domain.ModerationQueueItem
	itemsBySource      map[string]*domain.ModerationQueueItem
	createCount        int
}

func newChatGateRepository() *chatGateRepository {
	return &chatGateRepository{
		itemsByID:          map[string]*domain.ModerationQueueItem{},
		itemsByIdempotency: map[string]*domain.ModerationQueueItem{},
		itemsBySource:      map[string]*domain.ModerationQueueItem{},
	}
}

func (r *chatGateRepository) Create(_ context.Context, item *domain.ModerationQueueItem, _ *domain.QueueEvent) error {
	r.createCount++
	if _, exists := r.itemsByIdempotency[item.TenantID+"\x00"+item.IdempotencyKey]; exists {
		return domain.ErrDuplicateItem
	}
	if _, exists := r.itemsBySource[item.TenantID+"\x00"+string(item.SourceType)+"\x00"+item.SourceID]; exists {
		return domain.ErrDuplicateItem
	}
	r.itemsByID[item.ID] = item
	r.itemsByIdempotency[item.TenantID+"\x00"+item.IdempotencyKey] = item
	r.itemsBySource[item.TenantID+"\x00"+string(item.SourceType)+"\x00"+item.SourceID] = item
	return nil
}

func (r *chatGateRepository) Get(_ context.Context, tenantID, itemID string, _ bool) (*domain.ModerationQueueItem, error) {
	item, ok := r.itemsByID[itemID]
	if !ok || item.TenantID != tenantID {
		return nil, domain.ErrQueueItemNotFound
	}
	return item, nil
}

func (r *chatGateRepository) GetByIdempotencyKey(_ context.Context, tenantID, idempotencyKey string) (*domain.ModerationQueueItem, error) {
	item, ok := r.itemsByIdempotency[tenantID+"\x00"+idempotencyKey]
	if !ok {
		return nil, domain.ErrQueueItemNotFound
	}
	return item, nil
}

func (r *chatGateRepository) GetBySource(_ context.Context, tenantID string, sourceType domain.QueueSourceType, sourceID string) (*domain.ModerationQueueItem, error) {
	item, ok := r.itemsBySource[tenantID+"\x00"+string(sourceType)+"\x00"+sourceID]
	if !ok {
		return nil, domain.ErrQueueItemNotFound
	}
	return item, nil
}

func (r *chatGateRepository) List(context.Context, domain.ListQueueItemsFilter) ([]*domain.ModerationQueueItem, error) {
	return nil, nil
}

func (r *chatGateRepository) Update(context.Context, *domain.ModerationQueueItem, *domain.QueueEvent) error {
	return nil
}

func (r *chatGateRepository) SoftDelete(context.Context, string, string, string, time.Time, *domain.QueueEvent) error {
	return nil
}

func (r *chatGateRepository) ListEvents(context.Context, string, string, int, int) ([]*domain.QueueEvent, error) {
	return nil, nil
}

func TestChatModerationGatePublishesOnlyAllowDecision(t *testing.T) {
	now := time.Date(2026, 8, 23, 7, 30, 0, 0, time.UTC)
	tests := []struct {
		name        string
		evaluation  ruleengine.Result
		wantStatus  domain.QueueStatus
		wantPublish bool
	}{
		{
			name: "allow publishes approved event",
			evaluation: ruleengine.Result{
				Version: ruleengine.Version, Action: ruleengine.ActionAllow,
				Severity: domain.SeverityLow, Passed: true,
			},
			wantStatus: domain.StatusApproved, wantPublish: true,
		},
		{
			name: "block stays in moderation queue",
			evaluation: ruleengine.Result{
				Version: ruleengine.Version, Action: ruleengine.ActionBlock, Status: domain.StatusBlocked,
				Severity: domain.SeverityHigh, Priority: 90, RiskScore: 0.9, Passed: false,
			},
			wantStatus: domain.StatusBlocked,
		},
		{
			name: "review stays in moderation queue",
			evaluation: ruleengine.Result{
				Version: ruleengine.Version, Action: ruleengine.ActionReview, Status: domain.StatusInReview,
				Severity: domain.SeverityMedium, Priority: 50, RiskScore: 0.5, Passed: false,
			},
			wantStatus: domain.StatusInReview,
		},
		{
			name: "escalate stays in moderation queue",
			evaluation: ruleengine.Result{
				Version: ruleengine.Version, Action: ruleengine.ActionEscalate, Status: domain.StatusEscalated,
				Severity: domain.SeverityHigh, Priority: 80, RiskScore: 0.8, Passed: false,
			},
			wantStatus: domain.StatusEscalated,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			repo := newChatGateRepository()
			publisher := &recordingChatPublisher{}
			gate := NewChatModerationGate(repo, publisher, ChatModerationGateOptions{
				Clock:      chatGateClock{now: now},
				RuleEngine: fixedRuleEvaluator{result: test.evaluation},
			})

			result, err := gate.Moderate(context.Background(), rawChatEvent("Giá sản phẩm này bao nhiêu?"))
			if err != nil {
				t.Fatalf("Moderate() error = %v", err)
			}
			if result.QueueItem == nil || result.QueueItem.Status != test.wantStatus {
				t.Fatalf("queue status = %#v, want %q", result.QueueItem, test.wantStatus)
			}
			if got := len(repo.itemsByID); got != 1 {
				t.Fatalf("persisted queue items = %d, want 1", got)
			}
			if result.Published != test.wantPublish || (len(publisher.events) == 1) != test.wantPublish {
				t.Fatalf("published = %v/events=%d, want %v", result.Published, len(publisher.events), test.wantPublish)
			}
			if !test.wantPublish {
				return
			}
			published := publisher.events[0]
			if published.topic != domain.TopicChatMessageApproved || published.event.EventType != domain.TopicChatMessageApproved {
				t.Fatalf("approved event topic/type = %q/%q", published.topic, published.event.EventType)
			}
			payload, ok := published.event.Payload.(map[string]any)
			if !ok {
				t.Fatalf("approved payload type = %T, want map[string]any", published.event.Payload)
			}
			metadata, _ := payload["metadata"].(map[string]any)
			moderation, _ := metadata["moderation"].(map[string]any)
			if moderation["status"] != string(domain.StatusApproved) || moderation["approved"] != true {
				t.Fatalf("approved moderation metadata = %#v", moderation)
			}
		})
	}
}

func TestChatModerationGateReplayIsIdempotentAndRepublishesApprovedEvent(t *testing.T) {
	repo := newChatGateRepository()
	publisher := &recordingChatPublisher{}
	gate := NewChatModerationGate(repo, publisher, ChatModerationGateOptions{
		RuleEngine: fixedRuleEvaluator{result: ruleengine.Result{
			Version: ruleengine.Version, Action: ruleengine.ActionAllow,
			Severity: domain.SeverityLow, Passed: true,
		}},
	})
	event := rawChatEvent("Tôi muốn xem sản phẩm này")

	first, err := gate.Moderate(context.Background(), event)
	if err != nil {
		t.Fatalf("first Moderate() error = %v", err)
	}
	second, err := gate.Moderate(context.Background(), event)
	if err != nil {
		t.Fatalf("second Moderate() error = %v", err)
	}
	if first.Duplicate || !second.Duplicate {
		t.Fatalf("duplicate flags first/second = %v/%v", first.Duplicate, second.Duplicate)
	}
	if len(repo.itemsByID) != 1 || len(publisher.events) != 2 {
		t.Fatalf("queue/published counts = %d/%d, want 1/2", len(repo.itemsByID), len(publisher.events))
	}
	if publisher.events[0].event.EventID != publisher.events[1].event.EventID {
		t.Fatalf("approved replay event IDs differ: %q != %q", publisher.events[0].event.EventID, publisher.events[1].event.EventID)
	}
}

func TestChatModerationGateReplayRepairsPublishFailureAfterDecisionPersisted(t *testing.T) {
	repo := newChatGateRepository()
	publisher := &recordingChatPublisher{err: errors.New("kafka unavailable")}
	gate := NewChatModerationGate(repo, publisher, ChatModerationGateOptions{
		RuleEngine: fixedRuleEvaluator{result: ruleengine.Result{
			Version: ruleengine.Version, Action: ruleengine.ActionAllow,
			Severity: domain.SeverityLow, Passed: true,
		}},
	})
	event := rawChatEvent("Cho tôi xem sản phẩm")

	if _, err := gate.Moderate(context.Background(), event); err == nil {
		t.Fatal("first Moderate() error = nil, want publish failure")
	}
	if len(repo.itemsByID) != 1 {
		t.Fatalf("persisted queue items = %d, want 1", len(repo.itemsByID))
	}
	publisher.err = nil
	replayed, err := gate.Moderate(context.Background(), event)
	if err != nil {
		t.Fatalf("replayed Moderate() error = %v", err)
	}
	if !replayed.Duplicate || !replayed.Published || len(publisher.events) != 1 {
		t.Fatalf("replay result = %#v/events=%d, want duplicate published once", replayed, len(publisher.events))
	}
}

func TestChatModerationGateRejectsIdempotencyContentConflict(t *testing.T) {
	repo := newChatGateRepository()
	publisher := &recordingChatPublisher{}
	gate := NewChatModerationGate(repo, publisher, ChatModerationGateOptions{
		RuleEngine: fixedRuleEvaluator{result: ruleengine.Result{
			Version: ruleengine.Version, Action: ruleengine.ActionAllow,
			Severity: domain.SeverityLow, Passed: true,
		}},
	})
	if _, err := gate.Moderate(context.Background(), rawChatEvent("Nội dung an toàn")); err != nil {
		t.Fatalf("first Moderate() error = %v", err)
	}
	conflict := rawChatEvent("Nội dung đã bị thay đổi")
	if _, err := gate.Moderate(context.Background(), conflict); !errors.Is(err, domain.ErrDuplicateItem) {
		t.Fatalf("conflicting Moderate() error = %v, want ErrDuplicateItem", err)
	}
	if len(publisher.events) != 1 {
		t.Fatalf("published events = %d, want 1", len(publisher.events))
	}
}

func TestChatModerationGateRejectsTenantMismatch(t *testing.T) {
	gate := NewChatModerationGate(newChatGateRepository(), &recordingChatPublisher{}, ChatModerationGateOptions{})
	event := rawChatEvent("Xin chào")
	event.TenantID = "tenant-other"

	if _, err := gate.Moderate(context.Background(), event); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("Moderate() error = %v, want validation error", err)
	}
}

func rawChatEvent(message string) eventbus.Event {
	return eventbus.Event{
		EventID:       "evt-chat-1",
		EventType:     domain.TopicChatMessageReceived,
		EventVersion:  domain.ChatEventVersion,
		TenantID:      "tenant-1",
		SessionID:     "session-1",
		CorrelationID: "corr-1",
		OccurredAt:    time.Date(2026, 8, 23, 7, 0, 0, 0, time.UTC),
		Payload: map[string]any{
			"event_id":            "evt-chat-1",
			"request_id":          "req-chat-1",
			"correlation_id":      "corr-1",
			"idempotency_key":     "chat-idem-1",
			"tenant_id":           "tenant-1",
			"session_id":          "session-1",
			"stream_id":           "session-1",
			"platform":            domain.PlatformTikTok,
			"platform_message_id": "platform-message-1",
			"message_id":          "platform-message-1",
			"user_id":             "viewer-1",
			"user_name":           "Người xem",
			"message":             message,
			"normalized_text":     message,
			"language":            "vi",
			"received_at":         "2026-08-23T07:00:00Z",
			"metadata": map[string]any{
				"provider": "tiktok",
			},
		},
	}
}
